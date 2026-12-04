package watch

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"twitter_read_play/internal/model"

	clt01 "workshop_inner_sdk"
)

// 轻量版（twitter-read-play-light）直接朗读桥接：
//
// 完整版的播报必须先下发角色包（人设 / 音色 / VRM）再朗读；轻量版明确不建角色，
// 所以这里只把文本交给设备当前槽位角色的声音，复用同一套「等真正播完」的判定，
// 避免另写一份播放状态机（≥1.5.3 是 tts/utterances 任务态，旧固件是 tts_audition）。
//
// 这些函数只被 internal/light 调用；放在 watch 包是因为播放状态机（waitPlaybackDone、
// playbackBaseline、watchDeviceStop、auditionState）都在这里且不导出。

// LightSpeechText 轻量版播报文本：与完整版同一套规则（引用 / 转发合并、去链接、@x → at x）。
func LightSpeechText(tw model.Tweet) string {
	return speakableText(playbackText(tw))
}

// PlayLightText 用设备当前槽位角色的声音朗读一段文本，并等待设备播完。
// slot <= 0 时读取设备当前激活槽位；不下发角色包、不切换槽位。
// ctx 取消时会尽力让设备立刻停声（≥1.5.3 可取消朗读任务；旧固件由设备自然放完）。
func PlayLightText(ctx context.Context, c *clt01.Client, slot int, text string) error {
	if c == nil {
		return errors.New("设备客户端为空")
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return errors.New("播报文本为空")
	}
	if slot <= 0 {
		if s, _, err := c.CurrentSlot(); err == nil && s > 0 {
			slot = s
		}
	}
	if slot <= 0 {
		slot = 1
	}
	cc := &clt01.CallContext{Slot: slot}

	if c.TTSUtteranceAvailable() {
		res, err := c.TTSUtteranceCtx(ctx, slot, text, "")
		if err != nil {
			return err
		}
		stop := watchDeviceStop(ctx, c, "tts-utterances", "", res.UtteranceID)
		out := waitPlaybackDone(ctx, c, cc, "tts-utterances", 0, text, res.UtteranceID)
		stop()
		return lightOutcomeErr(ctx, out)
	}

	ch, err := c.GetCharacterCtx(ctx, slot)
	if err != nil {
		return fmt.Errorf("读取设备槽位 %d 角色失败: %w", slot, err)
	}
	if ch.VoiceID == "" && ch.GroupKey == "" {
		return fmt.Errorf("设备槽位 %d 没有可用音色", slot)
	}
	baseline := playbackBaseline(ctx, c, "tts")
	if err := c.TTSAuditionCtx(ctx, ch.VoiceID, text, ch.GroupKey); err != nil {
		return err
	}
	stop := watchDeviceStop(ctx, c, "tts", "", "")
	out := waitPlaybackDone(ctx, c, cc, "tts", baseline, text, "")
	stop()
	return lightOutcomeErr(ctx, out)
}

// lightOutcomeErr 把播放等待结论转成调用方能展示的错误。
// 用户停止（ctx 取消）不算失败：返回 ctx.Err()，播放器据此标记 stopped。
func lightOutcomeErr(ctx context.Context, out playbackOutcome) error {
	if out.Stopped || ctx.Err() != nil {
		return ctx.Err()
	}
	if !out.OK {
		return errors.New(out.errMsg())
	}
	return nil
}
