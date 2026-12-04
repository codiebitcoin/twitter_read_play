// 轻量版单页：handle → 登录 X → 自动抓最新推文 → 从最新到最旧逐条播报。
//
// 状态都来自 GET /api/light/state（低频轮询）；登录中的 3s 探测单独走
// /api/light/login/status，连上后立即触发 /api/light/start。
import { useCallback, useEffect, useRef, useState } from 'react';
import { api, post } from './api.js';
import { getLang, LANGS, setLang, t } from './i18n.js';

export default function App() {
  const [lang, setLangCode] = useState(getLang());
  const [state, setState] = useState(null);
  const [phase, setPhase] = useState('home'); // home | logging | starting | player
  const [handle, setHandle] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [actErr, setActErr] = useState('');
  const [devOpen, setDevOpen] = useState(false);
  const inited = useRef(false);
  const loginAt = useRef(0);
  const activeRef = useRef(null);

  const loadState = useCallback(async () => {
    try {
      const s = await api('/api/light/state');
      setState(s);
      if (!inited.current) {
        inited.current = true;
        if (s.handle) setHandle(s.handle);
        if (s.tweets && s.tweets.length) setPhase('player');
        if (!s.machine) setDevOpen(true);
      }
    } catch {
      /* 轮询失败静默：窗口启动瞬间偶发 */
    }
  }, []);

  const start = useCallback(async () => {
    setErr('');
    setPhase('starting');
    try {
      const res = await post('/api/light/start');
      setState((s) =>
        s
          ? {
              ...s,
              handle: res.handle,
              tweets: res.tweets,
              player: { status: 'playing', index: 0, total: res.tweets.length },
            }
          : s,
      );
      setPhase('player');
      loadState();
    } catch (e) {
      setErr(e.message);
      setPhase('home');
      loadState();
    }
  }, [loadState]);

  useEffect(() => {
    loadState();
    const timer = setInterval(loadState, 2500);
    return () => clearInterval(timer);
  }, [loadState]);

  // 登录中：每 3s 探测一次；连上就自动开始播报。3 分钟没结果回首页。
  useEffect(() => {
    if (phase !== 'logging') return undefined;
    loginAt.current = Date.now();
    const timer = setInterval(async () => {
      if (Date.now() - loginAt.current > 180000) {
        clearInterval(timer);
        setErr('登录超时，请重试');
        setPhase('home');
        return;
      }
      try {
        const st = await api('/api/light/login/status');
        if (st.connected) {
          clearInterval(timer);
          start();
        }
      } catch {
        /* 登录页导航中，忽略 */
      }
    }, 3000);
    return () => clearInterval(timer);
  }, [phase, start]);

  // 播报中把当前条滚到可视区域中间
  useEffect(() => {
    if (phase === 'player' && activeRef.current) {
      activeRef.current.scrollIntoView({ block: 'center', behavior: 'smooth' });
    }
  }, [phase, state?.player?.index]);

  const login = async () => {
    const h = handle.trim();
    if (!h) return;
    setErr('');
    setBusy(true);
    try {
      await post('/api/light/login', { handle: h });
      setPhase('logging');
    } catch (e) {
      setErr(e.message);
    } finally {
      setBusy(false);
    }
  };

  const primary = async () => {
    const h = handle.trim();
    if (!h) return;
    setErr('');
    if (state?.x?.connected) {
      // 已登录时不会走 /login，但仍要把输入框里的新 handle 存下来再开始。
      try {
        await post('/api/light/handle', { handle: h });
      } catch (e) {
        setErr(e.message);
        return;
      }
      start();
      return;
    }
    login();
  };

  const cancelLogin = async () => {
    try {
      await post('/api/light/login/close');
    } catch {
      /* 关窗失败不影响回首页 */
    }
    setPhase('home');
  };

  const stop = async () => {
    try {
      await post('/api/light/stop');
    } catch {
      /* ignore */
    }
    loadState();
  };

  // 回到首页换账号 / 换设备（设备与登录态都会保留，只是离开播放页）。
  const backHome = async () => {
    try {
      await post('/api/light/stop');
      await post('/api/light/login/close');
    } catch {
      /* ignore */
    }
    setPhase('home');
    loadState();
  };

  // 点列表任意一条：从这条开始播，后面继续往下播。
  const playIndex = async (i) => {
    setActErr('');
    try {
      await post('/api/light/play-one', { index: i });
      setState((s) =>
        s ? { ...s, player: { ...s.player, status: 'playing', index: i, error: '' } } : s,
      );
    } catch (e) {
      setActErr(e.message);
    }
  };

  const changeLang = (code) => {
    setLang(code);
    setLangCode(code);
  };

  const x = state?.x || {};
  const machine = state?.machine;
  const player = state?.player || { status: 'idle', index: -1, total: 0 };
  const tweets = state?.tweets || [];
  const current = tweets[player.index];

  return (
    <div className="app">
      <header className="top">
        <div className="brand">
          <span className="mark">𝕏</span>
          <span className="brand-name">Twitter Read Play</span>
          <span className="light">LIGHT</span>
        </div>
        <select className="lang" value={lang} onChange={(e) => changeLang(e.target.value)}>
          {LANGS.map(([code, label]) => (
            <option key={code} value={code}>{label}</option>
          ))}
        </select>
      </header>

      <main className="main">
        {phase === 'player' ? (
          <PlayerView
            handle={state?.handle || handle}
            x={x}
            machine={machine}
            player={player}
            tweets={tweets}
            current={current}
            activeRef={activeRef}
            onStop={stop}
            onReplay={start}
            onRefresh={start}
            onBack={backHome}
            onPlayIndex={playIndex}
            actionError={actErr}
          />
        ) : (
          <section className="card hero">
            <h1 className="hero-title">{t('heroTitle')}</h1>
            <p className="hero-sub">{t('heroSub')}</p>

            {phase === 'logging' ? (
              <div className="wait">
                <span className="spinner" />
                <div>
                  <div className="wait-title">{t('loginWaiting')}</div>
                  <div className="muted small">{t('loginHint')}</div>
                </div>
                <button className="btn ghost" onClick={cancelLogin}>{t('cancel')}</button>
              </div>
            ) : (
              <>
                <div className="handle-row">
                  <span className="at">@</span>
                  <input
                    className="input handle-input"
                    value={handle}
                    placeholder={t('handlePlaceholder')}
                    spellCheck={false}
                    autoFocus
                    disabled={phase === 'starting'}
                    onChange={(e) => setHandle(e.target.value)}
                    onKeyDown={(e) => e.key === 'Enter' && primary()}
                  />
                </div>
                <div className="actions">
                  <button
                    className="btn accent"
                    disabled={busy || phase === 'starting' || !handle.trim()}
                    onClick={primary}
                  >
                    {phase === 'starting' ? t('starting') : x.connected ? t('startBtn') : t('loginBtn')}
                  </button>
                  {x.connected ? (
                    <span className="badge ok">{x.account || 'X'} ✓</span>
                  ) : null}
                  {x.connected ? (
                    <button className="btn link" onClick={login} disabled={busy || phase === 'starting'}>
                      {t('relogin')}
                    </button>
                  ) : null}
                </div>
              </>
            )}

            {err ? <div className="error">{err}</div> : null}
            <p className="hint">{t('voiceHint')}</p>

            <div className="device-strip">
              <span className={'dot ' + (machine?.paired && machine?.connected ? 'ok' : machine?.paired ? 'warn' : '')} />
              <span className="device-name">
                {!machine
                  ? t('deviceNone')
                  : machine.paired
                    ? (machine.connected ? t('deviceConnected') : t('deviceOffline')) + ' · ' + (machine.name || machine.addr)
                    : t('deviceNone')}
              </span>
              <span className="spacer" />
              <button className="btn mini ghost" onClick={() => setDevOpen((v) => !v)}>
                {machine?.paired ? t('deviceChange') : t('deviceScan')}
              </button>
            </div>

            {devOpen ? (
              <DevicePanel
                machine={machine}
                onPaired={(mc) => {
                  setDevOpen(false);
                  setState((s) => (s ? { ...s, machine: mc } : s));
                  loadState();
                }}
                onClose={() => setDevOpen(false)}
              />
            ) : null}
          </section>
        )}
      </main>
    </div>
  );
}

function PlayerView({ handle, x, machine, player, tweets, current, activeRef, onStop, onReplay, onRefresh, onBack, onPlayIndex, actionError }) {
  const total = player.total || tweets.length;
  const playing = player.status === 'playing';
  const progress = total > 0 ? Math.round(((Math.min(player.index, total - 1) + 1) / total) * 100) : 0;
  const statusLabel =
    player.status === 'done' ? t('done')
      : player.status === 'stopped' ? t('stopped')
        : player.status === 'error' ? t('errorTitle')
          : t('playing');
  const account = x?.account && x.account !== '@' + handle ? x.account : '';

  return (
    <section className="player-wrap">
      <div className="card now">
        <div className="now-head">
          <span className={'badge ' + (playing ? 'accent' : player.status === 'error' ? 'bad' : 'mut')}>
            {statusLabel}
            {playing && total > 0 ? ` ${player.index + 1} / ${total}` : ''}
          </span>
          <span className="spacer" />
          <span className="muted small">@{handle}</span>
          {account ? <span className="badge mut small">{account}</span> : null}
          {machine?.name ? <span className="badge mut small">{machine.name}</span> : null}
          <button className="btn link" onClick={onBack}>{t('changeAccount')}</button>
        </div>
        <p className="now-text">{current?.text || (playing ? '…' : '')}</p>
        {current?.retweet ? <QuoteBlock q={current.retweet} label={t('retweeted')} /> : null}
        {current?.quote ? <QuoteBlock q={current.quote} label={t('quoting')} /> : null}
        {current?.link ? (
          <a className="now-link" href={current.link} target="_blank" rel="noopener">
            {current.link}
          </a>
        ) : null}
        {player.status === 'error' && player.error ? (
          <div className="error">{player.error}</div>
        ) : null}
        {actionError ? <div className="error">{actionError}</div> : null}
        <div className="row">
          <button className="btn" onClick={playing ? onStop : onReplay}>
            {playing ? t('stop') : t('replay')}
          </button>
          <button className="btn ghost" onClick={onRefresh}>{t('refresh')}</button>
          <span className="spacer" />
          <span className="muted small">{total} {t('countLabel')}</span>
        </div>
        <div className="progress"><div className="progress-fill" style={{ width: progress + '%' }} /></div>
      </div>

      {tweets.length === 0 ? (
        <p className="empty">{t('empty')}</p>
      ) : (
        <ol className="tweets">
          {tweets.map((tw, i) => {
            const cls = i === player.index && playing ? 'on' : i < player.index || player.status === 'done' ? 'done' : '';
            return (
              <li
                key={tw.id || i}
                className={cls}
                ref={i === player.index ? activeRef : null}
                role="button"
                tabIndex={0}
                title={t('playThis')}
                onClick={() => onPlayIndex(i)}
                onKeyDown={(e) => {
                  if (e.key === 'Enter' || e.key === ' ') {
                    e.preventDefault();
                    onPlayIndex(i);
                  }
                }}
              >
                <span className="n">{i + 1}</span>
                <span className="txt">
                  {tw.text}
                  {tw.retweet ? (
                    <span className="quote-line">
                      <b>@{tw.retweet.user}</b> {tw.retweet.text}
                    </span>
                  ) : null}
                  {tw.quote ? (
                    <span className="quote-line">
                      <b>@{tw.quote.user}</b> {tw.quote.text}
                    </span>
                  ) : null}
                </span>
              </li>
            );
          })}
        </ol>
      )}
    </section>
  );
}

// QuoteBlock 现在播报这条的引用/转推内容（与朗读内容一致）。
function QuoteBlock({ q, label }) {
  return (
    <div className="quote-box">
      <div className="quote-who">
        {label}
        {q.user ? ` · @${q.user}` : ''}
      </div>
      {q.text ? <div className="quote-what">{q.text}</div> : null}
    </div>
  );
}

// DevicePanel 首次（无设备）自动扫描；选中地址后立刻请求配对，再输入设备屏幕上的 6 位码。
function DevicePanel({ machine, onPaired, onClose }) {
  const [devices, setDevices] = useState(null);
  const [scanning, setScanning] = useState(false);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [pair, setPair] = useState(null);
  const [code, setCode] = useState('');
  const [manual, setManual] = useState('');
  const scannedOnce = useRef(false);

  const scan = async () => {
    setScanning(true);
    setErr('');
    setDevices(null);
    try {
      const res = await api('/api/light/machines/scan');
      setDevices(res.devices || []);
    } catch (e) {
      setErr(e.message);
    } finally {
      setScanning(false);
    }
  };

  useEffect(() => {
    if (!scannedOnce.current) {
      scannedOnce.current = true;
      scan();
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const pick = async (addr) => {
    setBusy(true);
    setErr('');
    try {
      const res = await post('/api/light/machines/match', { addr });
      setPair(res.machine);
      setCode('');
    } catch (e) {
      setErr(e.message);
    } finally {
      setBusy(false);
    }
  };

  const confirm = async () => {
    if (!pair || !code.trim()) return;
    setBusy(true);
    setErr('');
    try {
      const res = await post(`/api/light/machines/${encodeURIComponent(pair.id)}/pair/confirm`, {
        code: code.trim(),
      });
      onPaired(res.machine);
    } catch (e) {
      setErr(e.message);
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="device-panel">
      {pair ? (
        <>
          <div className="panel-title">{t('devicePairHint')}</div>
          <div className="muted small">{pair.addr}</div>
          <div className="pair-row">
            <input
              className="input code-input"
              value={code}
              inputMode="numeric"
              maxLength={6}
              placeholder={t('deviceCodePlaceholder')}
              onChange={(e) => setCode(e.target.value.replace(/\D/g, ''))}
              onKeyDown={(e) => e.key === 'Enter' && confirm()}
              autoFocus
            />
            <button className="btn accent" disabled={busy || code.length < 6} onClick={confirm}>
              {t('deviceConfirm')}
            </button>
            <button className="btn ghost" disabled={busy} onClick={() => setPair(null)}>
              {t('cancel')}
            </button>
          </div>
        </>
      ) : (
        <>
          <div className="panel-title">
            {scanning ? t('deviceScanning') : t('devicePick')}
            {scanning ? <span className="spinner small-spin" /> : null}
          </div>
          {devices && devices.length === 0 ? <div className="muted small">{t('deviceNoDevice')}</div> : null}
          {devices && devices.length > 0 ? (
            <div className="devices">
              {devices.map((d) => (
                <button key={d.addr} className="device-item" disabled={busy} onClick={() => pick(d.addr)}>
                  <b>{d.addr}</b>
                  {d.rtt_ms != null ? <span className="muted small">{d.rtt_ms} ms</span> : null}
                </button>
              ))}
            </div>
          ) : null}
          <div className="row">
            <button className="btn mini ghost" disabled={scanning || busy} onClick={scan}>
              {t('deviceScan')}
            </button>
            <span className="spacer" />
            <button className="btn mini ghost" onClick={onClose}>{t('cancel')}</button>
          </div>

          {/* 扫描不到 / 设备不在同一网段时，直接填 IP 或 IP:端口 */}
          <div className="manual-title muted small">{t('deviceManual')}</div>
          <div className="manual-row">
            <input
              className="input manual-input"
              value={manual}
              placeholder={t('deviceAddrPlaceholder')}
              spellCheck={false}
              autoComplete="off"
              onChange={(e) => setManual(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && manual.trim() && !busy) pick(manual.trim());
              }}
            />
            <button className="btn mini" disabled={busy || !manual.trim()} onClick={() => pick(manual.trim())}>
              {t('deviceConnect')}
            </button>
          </div>
        </>
      )}
      {err ? <div className="error">{err}</div> : null}
    </div>
  );
}
