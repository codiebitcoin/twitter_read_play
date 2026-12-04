package light

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"twitter_read_play/internal/browser"
	"twitter_read_play/internal/machine"
	"twitter_read_play/internal/model"
	"twitter_read_play/internal/store"
)

// Config 轻量版服务依赖：只有 store / 设备 / 内置浏览器，没有 role/watch。
type Config struct {
	Store    *store.Store
	Machines *machine.Manager
	Browser  *browser.Manager
	Static   fs.FS

	// Desktop 桌面窗口模式（轻量版总是桌面）：Host/Origin/一次性 token 校验。
	Desktop bool
	// Origin 固定的对外 origin（http://localhost:真实端口），用于校验 Host/Origin。
	Origin string
	// DesktopToken 每次启动随机生成的窗口凭据。
	DesktopToken string
}

type Server struct {
	Config
	player *Player

	mu             sync.Mutex
	lastMachCheck  time.Time
	machConnected  bool
	machCheckError string
}

const (
	handleSetting = "light_handle"
	sessionCookie = "trp_light_session"
	tweetCount    = 20
)

func New(cfg Config) *Server {
	return &Server{Config: cfg, player: NewPlayer(cfg.Machines)}
}

// Close 停止当前播放（退出善后：Windows 上窗口关闭后进程还会有一小段收尾时间，
// 这里取消 ctx 能让 ≥1.5.3 的设备立刻停下当前朗读）。
func (s *Server) Close() {
	s.player.Stop()
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, r *http.Request) {
		s.json(w, map[string]string{"status": "ok"})
	})
	// 桌面窗口入口：?t=<token> 换会话 cookie；仅桌面模式可达。
	mux.HandleFunc("GET /desktop-start", s.desktopStart)

	mux.HandleFunc("GET /api/light/state", s.state)
	mux.HandleFunc("POST /api/light/handle", s.saveHandle)
	mux.HandleFunc("POST /api/light/login", s.openLogin)
	mux.HandleFunc("GET /api/light/login/status", s.loginStatus)
	mux.HandleFunc("POST /api/light/login/close", s.closeLogin)
	mux.HandleFunc("POST /api/light/start", s.start)
	mux.HandleFunc("POST /api/light/stop", s.stop)
	// 点列表里任意一条：从该条开始播（后续继续往后播）
	mux.HandleFunc("POST /api/light/play-one", s.playOne)

	mux.HandleFunc("GET /api/light/machines", s.listMachines)
	mux.HandleFunc("GET /api/light/machines/scan", s.scanMachines)
	mux.HandleFunc("POST /api/light/machines/match", s.matchMachine)
	mux.HandleFunc("DELETE /api/light/machines/{id}", s.deleteMachine)
	mux.HandleFunc("POST /api/light/machines/{id}/pair/confirm", s.confirmPair)
	mux.HandleFunc("POST /api/light/machines/{id}/pair/cancel", s.cancelPair)

	mux.HandleFunc("GET /", s.serveStatic)
	return s.auth(mux)
}

// ---------------- 状态 ----------------

type xStatus struct {
	Available bool   `json:"available"`
	Connected bool   `json:"connected"`
	Known     bool   `json:"known"`
	Account   string `json:"account,omitempty"`
	State     string `json:"state,omitempty"`
	Error     string `json:"error,omitempty"`
}

type machineView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Addr      string `json:"addr"`
	Paired    bool   `json:"paired"`
	Connected bool   `json:"connected"`
	Error     string `json:"error,omitempty"`
}

// quotedTweet 引用 / 转推的目标内容：主推文之外要一起展示（也一起朗读）的部分。
type quotedTweet struct {
	User string `json:"user,omitempty"`
	Text string `json:"text,omitempty"`
}

type tweetView struct {
	ID        string       `json:"id"`
	User      string       `json:"user"`
	Text      string       `json:"text"`
	CreatedAt string       `json:"created_at,omitempty"`
	Link      string       `json:"link,omitempty"`
	Images    []string     `json:"images,omitempty"`
	Quote     *quotedTweet `json:"quote,omitempty"`
	Retweet   *quotedTweet `json:"retweet,omitempty"`
}

type stateResponse struct {
	Handle  string       `json:"handle"`
	X       xStatus      `json:"x"`
	Machine *machineView `json:"machine,omitempty"`
	Player  PlayerState  `json:"player"`
	Tweets  []tweetView  `json:"tweets"`
}

func (s *Server) state(w http.ResponseWriter, r *http.Request) {
	s.maybeRefreshMachine()

	handle, _ := s.Store.GetSetting(handleSetting)
	x := xStatus{}
	if s.Browser != nil {
		x.Available = s.Browser.Available()
		st := s.Browser.Status(browser.ProviderX)
		x.Connected = st.Connected
		x.Known = st.Known
		x.Account = st.Account
		x.State = st.LoginState()
		x.Error = st.Error
	}

	s.mu.Lock()
	connected, checkErr := s.machConnected, s.machCheckError
	s.mu.Unlock()

	out := stateResponse{
		Handle:  handle,
		X:       x,
		Machine: s.machineView(connected, checkErr),
		Player:  s.player.Snapshot(),
		Tweets:  tweetViews(s.player.Tweets()),
	}
	if out.Tweets == nil {
		out.Tweets = []tweetView{}
	}
	s.json(w, out)
}

func (s *Server) machineView(connected bool, checkErr string) *machineView {
	mc := s.singleMachine()
	if mc == nil {
		return nil
	}
	return &machineView{
		ID: mc.ID, Name: mc.Name, Addr: mc.Addr,
		Paired: mc.Creds != nil, Connected: connected, Error: checkErr,
	}
}

func (s *Server) singleMachine() *model.Machine {
	if s.Machines == nil {
		return nil
	}
	list := s.Machines.List()
	if len(list) == 0 {
		return nil
	}
	return list[0]
}

// ---------------- handle / 登录 ----------------

// NormalizeHandle 接受 @handle、裸 handle、x.com/twitter.com 主页或状态链接，
// 统一成不含 @ 的 screen_name（X 用户名 1–15 位字母/数字/下划线）。
func NormalizeHandle(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", errors.New("请填写 Twitter 账号")
	}
	lower := strings.ToLower(s)
	if !strings.Contains(lower, "://") {
		for _, p := range []string{"x.com/", "www.x.com/", "twitter.com/", "www.twitter.com/", "mobile.twitter.com/"} {
			if strings.HasPrefix(lower, p) {
				s = "https://" + s
				break
			}
		}
	}
	if u, err := url.Parse(s); err == nil && u.Host != "" {
		host := strings.TrimPrefix(strings.ToLower(u.Host), "www.")
		if host == "x.com" || host == "twitter.com" || host == "mobile.twitter.com" {
			p := strings.Trim(u.Path, "/")
			if i := strings.Index(p, "/"); i >= 0 {
				p = p[:i]
			}
			s = p
		}
	}
	s = strings.TrimPrefix(strings.TrimSpace(s), "@")
	s = strings.TrimSuffix(s, "/")
	if !handleRe.MatchString(s) {
		return "", fmt.Errorf("不是有效的 X 账号: %q", raw)
	}
	return s, nil
}

var handleRe = regexp.MustCompile(`^[A-Za-z0-9_]{1,15}$`)

func (s *Server) saveHandle(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Handle string `json:"handle"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	h, err := NormalizeHandle(req.Handle)
	if err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	if err := s.Store.SetSetting(handleSetting, h); err != nil {
		s.fail(w, http.StatusInternalServerError, err)
		return
	}
	s.json(w, map[string]string{"handle": h})
}

func (s *Server) openLogin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Handle string `json:"handle"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	h, err := NormalizeHandle(req.Handle)
	if err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	if err := s.Store.SetSetting(handleSetting, h); err != nil {
		s.fail(w, http.StatusInternalServerError, err)
		return
	}
	if s.Browser == nil || !s.Browser.Available() {
		s.fail(w, http.StatusServiceUnavailable, errors.New("内置浏览器不可用（仅桌面模式）"))
		return
	}
	if err := s.Browser.OpenLogin(r.Context(), browser.ProviderX, langOf(r)); err != nil {
		s.fail(w, http.StatusBadGateway, err)
		return
	}
	s.json(w, map[string]any{"ok": true, "handle": h})
}

func (s *Server) loginStatus(w http.ResponseWriter, r *http.Request) {
	out := xStatus{}
	if s.Browser == nil || !s.Browser.Available() {
		out.Error = "内置浏览器不可用（仅桌面模式）"
		s.json(w, out)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	st, err := s.Browser.Probe(ctx, browser.ProviderX)
	if err != nil && st.Error == "" {
		st.Error = err.Error()
	}
	s.json(w, xStatus{
		Available: true,
		Connected: st.Connected,
		Known:     st.Known,
		Account:   st.Account,
		State:     st.LoginState(),
		Error:     st.Error,
	})
}

func (s *Server) closeLogin(w http.ResponseWriter, r *http.Request) {
	if s.Browser != nil {
		s.Browser.CloseLogin(browser.ProviderX)
	}
	s.json(w, map[string]bool{"ok": true})
}

// ---------------- 抓取 + 播放 ----------------

func (s *Server) start(w http.ResponseWriter, r *http.Request) {
	handle, _ := s.Store.GetSetting(handleSetting)
	if handle == "" {
		s.fail(w, http.StatusBadRequest, errors.New("请先填写 Twitter 账号"))
		return
	}
	mc := s.singleMachine()
	if mc == nil || mc.Creds == nil {
		s.fail(w, http.StatusBadRequest, errors.New("还没有匹配设备，请先连接 Codie"))
		return
	}
	if s.Browser == nil || !s.Browser.Available() {
		s.fail(w, http.StatusServiceUnavailable, errors.New("内置浏览器不可用（仅桌面模式）"))
		return
	}

	probeCtx, cancel := context.WithTimeout(r.Context(), 60*time.Second)
	defer cancel()
	st, err := s.Browser.Probe(probeCtx, browser.ProviderX)
	if err != nil && !st.Connected {
		msg := st.Error
		if msg == "" {
			msg = err.Error()
		}
		s.fail(w, http.StatusBadRequest, fmt.Errorf("还没登录 X: %s", msg))
		return
	}
	if !st.Connected {
		s.fail(w, http.StatusBadRequest, errors.New("还没登录 X，请先在登录窗口完成登录"))
		return
	}
	// 登录确认后收掉登录窗；抓取在工作窗里进行（共享同一个浏览器 profile）。
	s.Browser.CloseLogin(browser.ProviderX)

	fetchCtx, cancelFetch := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancelFetch()
	tweets, err := s.Browser.FetchXUser(fetchCtx, handle, tweetCount)
	if err != nil {
		s.fail(w, http.StatusBadGateway, fmt.Errorf("读取 @%s 的推文失败: %w", handle, err))
		return
	}
	tweets = sortTweetsNewestFirst(tweets)
	if len(tweets) == 0 {
		s.fail(w, http.StatusBadGateway, fmt.Errorf("没有读到 @%s 的推文（可能被限流或账号不存在）", handle))
		return
	}

	s.player.Play(tweets, mc.ID)
	s.refreshMachineStatus()
	s.json(w, map[string]any{
		"ok":     true,
		"handle": handle,
		"tweets": tweetViews(tweets),
	})
}

func (s *Server) stop(w http.ResponseWriter, r *http.Request) {
	s.player.Stop()
	s.json(w, map[string]bool{"ok": true})
}

// playOne 点击列表任意一条：从该条开始播放（并继续往后播），不重新抓取。
func (s *Server) playOne(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Index int `json:"index"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	tweets := s.player.Tweets()
	if len(tweets) == 0 {
		s.fail(w, http.StatusBadRequest, errors.New("还没有读取推文，请先开始播报"))
		return
	}
	if req.Index < 0 || req.Index >= len(tweets) {
		s.fail(w, http.StatusBadRequest, errors.New("推文序号无效"))
		return
	}
	mc := s.singleMachine()
	if mc == nil || mc.Creds == nil {
		s.fail(w, http.StatusBadRequest, errors.New("还没有匹配设备，请先连接 Codie"))
		return
	}
	s.player.PlayFrom(tweets, mc.ID, req.Index)
	s.json(w, map[string]any{"ok": true, "index": req.Index})
}

// sortTweetsNewestFirst 最新 → 最旧：X 的雪花 ID 长度优先、同长度按字符串倒序。
func sortTweetsNewestFirst(tweets []model.Tweet) []model.Tweet {
	out := make([]model.Tweet, len(tweets))
	copy(out, tweets)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].ID, out[j].ID
		if len(a) != len(b) {
			return len(a) > len(b)
		}
		return a > b
	})
	return out
}

func tweetViews(tweets []model.Tweet) []tweetView {
	out := make([]tweetView, 0, len(tweets))
	for _, tw := range tweets {
		v := tweetView{
			ID: tw.ID, User: tw.User, Text: tw.EffectiveText(),
			CreatedAt: tw.CreatedAt, Link: tw.Link, Images: tw.Images,
		}
		if strings.TrimSpace(tw.QuotedText) != "" || tw.QuotedUser != "" {
			v.Quote = &quotedTweet{User: tw.QuotedUser, Text: tw.QuotedText}
		}
		if strings.TrimSpace(tw.RetweetText) != "" || tw.RetweetUser != "" {
			v.Retweet = &quotedTweet{User: tw.RetweetUser, Text: tw.RetweetText}
		}
		out = append(out, v)
	}
	return out
}

// ---------------- 设备：快速匹配 / 配对 ----------------

func (s *Server) listMachines(w http.ResponseWriter, r *http.Request) {
	s.refreshMachineStatus()
	s.mu.Lock()
	connected, checkErr := s.machConnected, s.machCheckError
	s.mu.Unlock()
	s.json(w, map[string]any{"machine": s.machineView(connected, checkErr)})
}

func (s *Server) scanMachines(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 40*time.Second)
	defer cancel()
	res := machine.Discover(ctx, machine.DefaultPort, 450*time.Millisecond)
	s.json(w, res)
}

// matchMachine 轻量版只保留一台设备：扫描到地址后清掉旧记录、添加并立即触发配对。
func (s *Server) matchMachine(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Addr string `json:"addr"`
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	addr := machine.NormalizeAddr(req.Addr)
	if addr == "" {
		s.fail(w, http.StatusBadRequest, errors.New("设备地址为空"))
		return
	}
	for _, old := range s.Machines.List() {
		_ = s.Machines.Delete(old.ID)
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = addr
	}
	mc, err := s.Machines.Add(name, addr, "")
	if err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	challenge, err := s.Machines.StartPair(mc.ID)
	if err != nil {
		s.fail(w, http.StatusBadGateway, fmt.Errorf("设备无响应，配对未开始: %w", err))
		return
	}
	s.json(w, map[string]any{
		"machine":      machineView{ID: mc.ID, Name: mc.Name, Addr: mc.Addr},
		"challenge_id": challenge,
	})
}

func (s *Server) confirmPair(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code string `json:"code"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	code := strings.TrimSpace(req.Code)
	if code == "" {
		s.fail(w, http.StatusBadRequest, errors.New("请填写设备上显示的配对码"))
		return
	}
	if _, err := s.Machines.ConfirmPair(r.PathValue("id"), code); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	mc := s.singleMachine()
	if mc != nil {
		go func() {
			if _, err := s.Machines.ProbeFirmware(mc.ID); err != nil {
				log.Printf("[light] probe firmware %s: %v", mc.Addr, err)
			}
		}()
	}
	s.refreshMachineStatus()
	s.mu.Lock()
	connected, checkErr := s.machConnected, s.machCheckError
	s.mu.Unlock()
	s.json(w, map[string]any{"machine": s.machineView(connected, checkErr)})
}

func (s *Server) cancelPair(w http.ResponseWriter, r *http.Request) {
	if err := s.Machines.CancelPair(r.PathValue("id")); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	s.json(w, map[string]bool{"ok": true})
}

func (s *Server) deleteMachine(w http.ResponseWriter, r *http.Request) {
	if err := s.Machines.Delete(r.PathValue("id")); err != nil {
		s.fail(w, http.StatusBadRequest, err)
		return
	}
	s.mu.Lock()
	s.machConnected, s.machCheckError, s.lastMachCheck = false, "", time.Time{}
	s.mu.Unlock()
	s.json(w, map[string]bool{"ok": true})
}

// maybeRefreshMachine state 轮询时最多每 15s 在后台 ping 一次设备，
// 既能让界面看到「离线/在线」变化，又不让每次轮询都等设备 HTTP。
func (s *Server) maybeRefreshMachine() {
	if s.singleMachine() == nil {
		return
	}
	s.mu.Lock()
	stale := s.lastMachCheck.IsZero() || time.Since(s.lastMachCheck) > 15*time.Second
	if stale {
		s.lastMachCheck = time.Now() // 先占位，避免并发重复 ping
	}
	s.mu.Unlock()
	if stale {
		go s.refreshMachineStatus()
	}
}

// refreshMachineStatus ping 一次设备并缓存结果（state 轮询不再打设备）。
func (s *Server) refreshMachineStatus() {
	mc := s.singleMachine()
	if mc == nil {
		s.mu.Lock()
		s.machConnected, s.machCheckError, s.lastMachCheck = false, "", time.Now()
		s.mu.Unlock()
		return
	}
	if mc.Creds == nil {
		s.mu.Lock()
		s.machConnected, s.machCheckError, s.lastMachCheck = false, "未配对", time.Now()
		s.mu.Unlock()
		return
	}
	st, err := s.Machines.Status(mc.ID)
	connected, _ := st["connected"].(bool)
	msg := ""
	if err != nil {
		msg = err.Error()
	} else if e, _ := st["error"].(string); e != "" {
		msg = e
	}
	s.mu.Lock()
	s.machConnected, s.machCheckError, s.lastMachCheck = connected, msg, time.Now()
	s.mu.Unlock()
}

// ---------------- 鉴权 / 静态页 ----------------

var publicPaths = map[string]bool{
	"/api/health":    true,
	"/desktop-start": true,
}

func (s *Server) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if publicPaths[r.URL.Path] {
			next.ServeHTTP(w, r)
			return
		}
		if s.Desktop {
			if !s.hostAllowed(r) {
				s.fail(w, http.StatusForbidden, errors.New("desktop: invalid host"))
				return
			}
			if o := r.Header.Get("Origin"); o != "" && s.Origin != "" &&
				!sameOrigin(o, s.Origin) && !devOriginAllowed(o) {
				s.fail(w, http.StatusForbidden, errors.New("desktop: cross-origin request"))
				return
			}
			if strings.HasPrefix(r.URL.Path, "/api/") && !s.authorized(r) {
				s.fail(w, http.StatusUnauthorized, errors.New("desktop: session required"))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) hostAllowed(r *http.Request) bool {
	host := r.Host
	if host == "" {
		return false
	}
	if s.Origin != "" {
		if u, err := url.Parse(s.Origin); err == nil {
			if p := u.Port(); p != "" {
				return host == "localhost:"+p || host == "127.0.0.1:"+p || host == "[::1]:"+p
			}
		}
	}
	return host == "localhost" || host == "127.0.0.1" || host == "[::1]"
}

func (s *Server) authorized(r *http.Request) bool {
	if s.DesktopToken == "" {
		return true
	}
	if credEq(r.Header.Get("X-Desktop-Token"), s.DesktopToken) {
		return true
	}
	if c, err := r.Cookie(sessionCookie); err == nil {
		return credEq(c.Value, s.DesktopToken)
	}
	return false
}

func credEq(a, b string) bool {
	if len(a) != len(b) || a == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func sameOrigin(a, b string) bool {
	ua, erra := url.Parse(a)
	ub, errb := url.Parse(b)
	if erra != nil || errb != nil {
		return a == b
	}
	return ua.Scheme == ub.Scheme && ua.Host == ub.Host
}

// devOriginAllowed 前端 `npm run dev`（vite 5173 / preview 4173）用；
// 只放行本机开发源，正式窗口仍只认 Origin。
func devOriginAllowed(origin string) bool {
	switch origin {
	case "http://localhost:5173", "http://127.0.0.1:5173",
		"http://localhost:4173", "http://127.0.0.1:4173":
		return true
	}
	return false
}

func (s *Server) desktopStart(w http.ResponseWriter, r *http.Request) {
	if !s.Desktop || s.DesktopToken == "" || !credEq(r.URL.Query().Get("t"), s.DesktopToken) {
		s.fail(w, http.StatusForbidden, errors.New("desktop: bad token"))
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name: sessionCookie, Value: s.DesktopToken, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteLaxMode,
		Expires: time.Now().Add(7 * 24 * time.Hour),
	})
	http.Redirect(w, r, "/", http.StatusFound)
}

func (s *Server) serveStatic(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	if path == "/" {
		path = "/index.html"
	} else if !strings.Contains(path[1:], ".") {
		path = "/index.html"
	}
	b, err := fs.ReadFile(s.Static, "front/dist"+path)
	if err != nil {
		// 带扩展名的资源缺失就是 404；无扩展名的是 SPA 路由，回退 index.html。
		if strings.Contains(path[1:], ".") {
			http.NotFound(w, r)
			return
		}
		path = "/index.html"
		b, err = fs.ReadFile(s.Static, "front/dist/index.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
	}
	switch {
	case strings.HasSuffix(path, ".js"):
		w.Header().Set("Content-Type", "text/javascript; charset=utf-8")
	case strings.HasSuffix(path, ".css"):
		w.Header().Set("Content-Type", "text/css; charset=utf-8")
	case strings.HasSuffix(path, ".svg"):
		w.Header().Set("Content-Type", "image/svg+xml")
	case strings.HasSuffix(path, ".png"):
		w.Header().Set("Content-Type", "image/png")
	default:
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
	}
	if path == "/index.html" {
		w.Header().Set("Cache-Control", "no-cache")
	} else {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	}
	_, _ = w.Write(b)
}

// langOf 登录窗顶栏提示文案的语言：跟随浏览器 Accept-Language。
func langOf(r *http.Request) string {
	v := strings.ToLower(r.Header.Get("Accept-Language"))
	switch {
	case strings.HasPrefix(v, "zh"):
		return "zh"
	case strings.HasPrefix(v, "ja"):
		return "ja"
	default:
		return "en"
	}
}

func (s *Server) json(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) fail(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}
