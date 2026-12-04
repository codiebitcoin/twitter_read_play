package light

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"twitter_read_play/internal/machine"
	"twitter_read_play/internal/model"
	"twitter_read_play/internal/store"
)

func newTestServer(t *testing.T) *Server {
	t.Helper()
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mm, err := machine.NewManager(st)
	if err != nil {
		t.Fatal(err)
	}
	return New(Config{
		Store: st, Machines: mm, Desktop: true,
		Origin: "http://localhost:7982", DesktopToken: "test-token",
	})
}

func do(s *Server, method, path, body string, withAuth bool) *httptest.ResponseRecorder {
	var rd *strings.Reader
	if body != "" {
		rd = strings.NewReader(body)
	} else {
		rd = strings.NewReader("")
	}
	req := httptest.NewRequest(method, path, rd)
	req.Host = "localhost:7982"
	req.Header.Set("Content-Type", "application/json")
	if withAuth {
		req.Header.Set("X-Desktop-Token", "test-token")
	}
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)
	return rec
}

func TestAuthRequiresToken(t *testing.T) {
	s := newTestServer(t)

	if rec := do(s, http.MethodGet, "/api/light/state", "", false); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated status = %d, want 401", rec.Code)
	}
	if rec := do(s, http.MethodGet, "/api/light/state", "", true); rec.Code != http.StatusOK {
		t.Fatalf("authenticated status = %d, want 200: %s", rec.Code, rec.Body.String())
	}
	// 健康检查免鉴权
	if rec := do(s, http.MethodGet, "/api/health", "", false); rec.Code != http.StatusOK {
		t.Fatalf("health status = %d", rec.Code)
	}
}

func TestAuthRejectsCrossOrigin(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/light/state", nil)
	req.Host = "localhost:7982"
	req.Header.Set("X-Desktop-Token", "test-token")
	req.Header.Set("Origin", "https://evil.example")
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin status = %d, want 403", rec.Code)
	}
}

func TestDesktopStartSetsCookie(t *testing.T) {
	s := newTestServer(t)

	req := httptest.NewRequest(http.MethodGet, "/desktop-start?t=test-token", nil)
	req.Host = "localhost:7982"
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusFound {
		t.Fatalf("desktop-start status = %d, want 302", rec.Code)
	}
	cookies := rec.Result().Cookies()
	if len(cookies) == 0 || cookies[0].Name != sessionCookie || cookies[0].Value != "test-token" {
		t.Fatalf("cookie = %+v", cookies)
	}

	req = httptest.NewRequest(http.MethodGet, "/desktop-start?t=wrong", nil)
	req.Host = "localhost:7982"
	rec = httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("bad token status = %d, want 403", rec.Code)
	}
}

func TestHandleNormalization(t *testing.T) {
	cases := map[string]string{
		"elonmusk":               "elonmusk",
		"  @elonmusk ":           "elonmusk",
		"https://x.com/elonmusk": "elonmusk",
		"x.com/elonmusk":         "elonmusk",
		"https://twitter.com/elonmusk/status/123": "elonmusk",
		"https://www.x.com/elonmusk/":             "elonmusk",
	}
	for raw, want := range cases {
		got, err := NormalizeHandle(raw)
		if err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		if got != want {
			t.Fatalf("%q => %q, want %q", raw, got, want)
		}
	}
	for _, bad := range []string{"", "@", "a b", "https://example.com/foo", "toolonghandle12345"} {
		if _, err := NormalizeHandle(bad); err == nil {
			t.Fatalf("%q should be rejected", bad)
		}
	}
}

func TestSaveHandleAndState(t *testing.T) {
	s := newTestServer(t)

	rec := do(s, http.MethodPost, "/api/light/handle", `{"handle":"@ElonMusk"}`, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("save handle status = %d: %s", rec.Code, rec.Body.String())
	}

	rec = do(s, http.MethodGet, "/api/light/state", "", true)
	if rec.Code != http.StatusOK {
		t.Fatalf("state status = %d", rec.Code)
	}
	var st stateResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatal(err)
	}
	if st.Handle != "ElonMusk" {
		t.Fatalf("handle = %q", st.Handle)
	}
	if st.Machine != nil {
		t.Fatalf("machine = %+v, want nil", st.Machine)
	}
	if st.Tweets == nil {
		t.Fatal("tweets should be an empty array, not null")
	}
	if st.Player.Status != statusIdle {
		t.Fatalf("player status = %q", st.Player.Status)
	}
}

func TestStartWithoutMachineFails(t *testing.T) {
	s := newTestServer(t)
	if err := s.Store.SetSetting(handleSetting, "elonmusk"); err != nil {
		t.Fatal(err)
	}
	rec := do(s, http.MethodPost, "/api/light/start", "", true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("start status = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "设备") {
		t.Fatalf("expected device error, got %s", rec.Body.String())
	}
}

func TestPlayOneRequiresFetchedTweets(t *testing.T) {
	s := newTestServer(t)
	rec := do(s, http.MethodPost, "/api/light/play-one", `{"index":1}`, true)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("play-one status = %d: %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "推文") {
		t.Fatalf("expected tweets error, got %s", rec.Body.String())
	}
}

func TestSortTweetsNewestFirst(t *testing.T) {
	in := []model.Tweet{
		{ID: "100"}, {ID: "1000"}, {ID: "99"},
	}
	out := sortTweetsNewestFirst(in)
	want := []string{"1000", "100", "99"}
	for i, id := range want {
		if out[i].ID != id {
			t.Fatalf("out[%d] = %s, want %s", i, out[i].ID, id)
		}
	}
}

func TestServeStatic(t *testing.T) {
	st, err := store.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	mm, err := machine.NewManager(st)
	if err != nil {
		t.Fatal(err)
	}
	s := New(Config{
		Store: st, Machines: mm,
		Static: fstest.MapFS{
			"front/dist/index.html":    &fstest.MapFile{Data: []byte("<html>light-app</html>")},
			"front/dist/assets/app.js": &fstest.MapFile{Data: []byte("console.log(1)")},
		},
	})
	// 非桌面模式不校验凭据，方便验证静态资源与 SPA 回退。
	for _, path := range []string{"/", "/player", "/assets/app.js"} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		s.Routes().ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status = %d", path, rec.Code)
		}
		if path == "/assets/app.js" && !strings.Contains(rec.Body.String(), "console.log") {
			t.Fatalf("%s served wrong content: %s", path, rec.Body.String())
		}
		if path != "/assets/app.js" && !strings.Contains(rec.Body.String(), "light-app") {
			t.Fatalf("%s did not fall back to index: %s", path, rec.Body.String())
		}
	}
}
