// Package light 是 twitter-read-play-light 的最小后端：
// 填 handle → 打开 X 登录窗 → 登录完成后抓最新推文 → 用设备当前槽位的声音逐条朗读。
//
// 与完整版的区别：不建角色、不配数据源、不轮询、不复用完整版数据目录。
// 播放直接走设备 TTS（watch.PlayLightText），因此 role/watch 的管理器都不在这里初始化。
package light

import (
	"context"
	"strings"
	"sync"
	"time"

	"twitter_read_play/internal/machine"
	"twitter_read_play/internal/model"
	"twitter_read_play/internal/watch"
)

// Player 顺序播放器：一条播完再放下一条（最新 → 最旧），可随时停止。
type Player struct {
	mu     sync.Mutex
	cancel context.CancelFunc
	status string // idle | playing | stopped | done | error
	index  int    // 当前正在播的下标；未开始时 -1
	tweets []model.Tweet
	errMsg string
	// gen 每轮播放递增：旧 goroutine 收尾时发现 gen 已变就不再覆盖新一轮状态。
	gen int
	// playFn 便于测试注入；默认用匹配到的设备客户端朗读。
	playFn func(ctx context.Context, machineID, text string) error
}

const (
	statusIdle    = "idle"
	statusPlaying = "playing"
	statusStopped = "stopped"
	statusDone    = "done"
	statusError   = "error"
)

// lightGap 两条推文之间留一点停顿，避免设备端连读成一串。
const lightGap = 700 * time.Millisecond

func NewPlayer(machines *machine.Manager) *Player {
	p := &Player{status: statusIdle, index: -1}
	p.playFn = func(ctx context.Context, machineID, text string) error {
		c, err := machines.Client(machineID)
		if err != nil {
			return err
		}
		return watch.PlayLightText(ctx, c, 0, text)
	}
	return p
}

// Play 从最新一条开始按列表顺序播放（调用方保证列表已按时间倒序）。
func (p *Player) Play(tweets []model.Tweet, machineID string) {
	p.PlayFrom(tweets, machineID, 0)
}

// PlayFrom 从列表第 start 条开始播放并继续往后播（点击列表任意一条时使用）。
func (p *Player) PlayFrom(tweets []model.Tweet, machineID string, start int) {
	if len(tweets) == 0 {
		return
	}
	if start < 0 || start >= len(tweets) {
		start = 0
	}
	p.Stop()

	ctx, cancel := context.WithCancel(context.Background())
	list := make([]model.Tweet, len(tweets))
	copy(list, tweets)

	p.mu.Lock()
	p.gen++
	gen := p.gen
	p.cancel = cancel
	p.tweets = list
	p.status = statusPlaying
	p.index = start
	p.errMsg = ""
	p.mu.Unlock()

	go p.run(ctx, gen, list, machineID, start)
}

// Stop 取消当前播放（正在朗读的那条也会尽力让设备停下）。
func (p *Player) Stop() {
	p.mu.Lock()
	cancel := p.cancel
	p.cancel = nil
	playing := p.status == statusPlaying
	if playing {
		p.status = statusStopped
	}
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

func (p *Player) run(ctx context.Context, gen int, tweets []model.Tweet, machineID string, start int) {
	for i := start; i < len(tweets); i++ {
		if ctx.Err() != nil {
			p.finish(gen, statusStopped, "")
			return
		}
		p.mu.Lock()
		if gen != p.gen { // 已经被新一轮 Play 取代
			p.mu.Unlock()
			return
		}
		p.index = i
		p.mu.Unlock()

		text := watch.LightSpeechText(tweets[i])
		if strings.TrimSpace(text) == "" {
			continue // 纯图片/视频且没有可读内容的推文：跳过，不打断整轮
		}
		if err := p.playFn(ctx, machineID, text); err != nil {
			if ctx.Err() != nil {
				p.finish(gen, statusStopped, "")
			} else {
				p.finish(gen, statusError, err.Error())
			}
			return
		}
		if !sleepCtx(ctx, lightGap) {
			p.finish(gen, statusStopped, "")
			return
		}
	}
	p.finish(gen, statusDone, "")
}

func (p *Player) finish(gen int, status, errMsg string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if gen != p.gen {
		return
	}
	p.status = status
	p.errMsg = errMsg
	if status == statusDone {
		p.index = len(p.tweets)
	}
	p.cancel = nil
}

// PlayerState 前端轮询用的快照。
type PlayerState struct {
	Status  string `json:"status"`
	Index   int    `json:"index"`
	Total   int    `json:"total"`
	Error   string `json:"error,omitempty"`
	Current string `json:"current,omitempty"`
}

func (p *Player) Snapshot() PlayerState {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := PlayerState{Status: p.status, Index: p.index, Total: len(p.tweets), Error: p.errMsg}
	if p.index >= 0 && p.index < len(p.tweets) {
		out.Current = p.tweets[p.index].EffectiveText()
	}
	return out
}

// Tweets 当前这一轮的推文列表（已按时间倒序）。
func (p *Player) Tweets() []model.Tweet {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]model.Tweet, len(p.tweets))
	copy(out, p.tweets)
	return out
}

func sleepCtx(ctx context.Context, d time.Duration) bool {
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
