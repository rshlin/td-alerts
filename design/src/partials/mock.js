// The rig only: an engine in memory with the answers of api/openapi.yaml, and the states named in docs/use-cases.md.
// Today in the mockup is 12 Dec 2026, a Saturday: only crypto ticks, stocks have daily candles up to Friday.
window.mountDesk = function mountDesk(rig, states, first) {
  const wait = (ms) => new Promise((r) => setTimeout(r, ms));
  const ago = (min, ms = 0) => new Date(Date.now() - min * 60_000 - ms).toISOString();
  const price = { price: {} }, value = (v) => ({ value: v });
  const ind = (name, interval, p) => ({ indicator: { name, interval, ...p } });
  const RSI5 = 'rsi(5min,series_type=close,time_period=14)', RSID = 'rsi(1day,series_type=close,time_period=14)';
  const PE = 'statistics.valuations_metrics.trailing_pe';
  const RULES = [
    { rule_id: 'r1', name: 'Cheap and oversold', symbols: ['AAPL', 'MSFT', 'NVDA', 'AMD'], condition: { all: [{ left: ind('rsi', '1day', { time_period: 14 }), op: 'lt', right: value(30) }, { left: { field: PE }, op: 'lt', right: value(40) }] } },
    { rule_id: 'r2', name: '', symbols: ['EUR/USD'], condition: { left: price, op: 'crosses_above', right: value(1.085) } },
    { rule_id: 'r3', name: 'BTC breakout, RSI not hot', symbols: ['BTC/USD'], condition: { all: [{ left: price, op: 'crosses_above', right: ind('sma', '5min', { time_period: 20 }) }, { left: ind('rsi', '5min', { time_period: 14 }), op: 'lt', right: value(65) }] } },
    { rule_id: 'r4', name: 'ETH momentum', symbols: ['ETH/USD'], condition: { any: [{ left: ind('macd', '1h', { output: 'macd' }), op: 'crosses_above', right: ind('macd', '1h', { output: 'macd_signal' }) }, { all: [{ left: ind('roc', '1h', { time_period: 9 }), op: 'gt', right: value(2) }, { left: price, op: 'gt', right: value(4000) }] }] } },
    { rule_id: 'r5', name: 'Earnings beat', symbols: ['NVDA', 'TSLA'], condition: { left: { field: 'earnings.earnings.0.surprise_prc' }, op: 'gt', right: value(5) } },
    { rule_id: 'r6', name: 'Price above the 200 day average', symbols: ['SPY'], condition: { left: price, op: 'crosses_above', right: ind('sma', '1day', { time_period: 200 }) } },
  ];
  const at = (id, rule_id, symbol, trig, det, values) => ({ alert_id: id, rule_id, symbol, triggered_at: trig, detected_at: det, values });
  const btc = (id, min, p, rsi, sma) => at(id, 'r3', 'BTC/USD', ago(min, 212), ago(min), { price: p, [RSI5]: rsi, 'sma(5min,series_type=close,time_period=20)': sma, feed_time: Math.floor(Date.parse(ago(min, 212)) / 60000) * 60000 });
  const ALERTS = () => [
    btc('a9', 14, 101482.5, 58.31, 101455.2), btc('a8', 96, 101120.25, 61.07, 101098.9),
    at('a7', 'r4', 'ETH/USD', ago(131, 180), ago(131), { 'macd(1h,fast_period=12,series_type=close,signal_period=9,slow_period=26)': 12.8431, 'macd.macd_signal(1h,fast_period=12,series_type=close,signal_period=9,slow_period=26)': 12.6018, 'roc(1h,series_type=close,time_period=9)': 1.12, price: 3921.4, feed_time: Math.floor(Date.parse(ago(131, 180)) / 60000) * 60000 }),
    btc('a6', 205, 100874.75, 49.9, 100861.3),
    at('a5', 'r1', 'AMD', '2026-12-11T00:00:00.000Z', ago(1140), { [RSID]: 28.74, [PE]: 36.2 }),
    at('a4', 'r2', 'EUR/USD', ago(1325, 240), ago(1325), { price: 1.0852, feed_time: Math.floor(Date.parse(ago(1325, 240)) / 60000) * 60000 }),
    at('a3', 'r0', 'GBP/USD', ago(1502, 190), ago(1502), { price: 1.2701, feed_time: Math.floor(Date.parse(ago(1502, 190)) / 60000) * 60000 }),
    at('a2', 'r5', 'NVDA', '2026-12-10T00:00:00.000Z', ago(2620), { 'earnings.earnings.0.surprise_prc': 6.4 }),
  ];
  const NEWS = at('n1', 'r7', 'AAPL', ago(42), ago(40), { title: 'Apple announces date of its first quarter results call', url: 'https://example.com/press/apple-q1-call', news_id: 'n-1' });
  const PAST = { r1: [['AMD', '2026-12-11', 28.74, 36.2], ['NVDA', '2026-11-20', 29.5, 38.9], ['AMD', '2026-11-18', 29.12, 36.2]].map(([symbol, triggered_at, r, p]) => ({ symbol, triggered_at, values: { [RSID]: r, [PE]: p } })).reverse(),
    r2: [['2026-11-12', 1.0861], ['2026-12-03', 1.0874], ['2026-12-11', 1.0852]].map(([triggered_at, p]) => ({ symbol: 'EUR/USD', triggered_at, values: { price: p } })) };

  function engine() {
    const db = { rules: structuredClone(RULES), alerts: ALERTS(), feed: '', fault: {}, slow: 120 };
    const answer = async (name, fn) => {
      await wait(db.slow);
      if (db.fault[name] === 'hang') await new Promise(() => {});
      const f = db.fault[name] ?? db.fault.all;
      if (f) throw Object.assign(new Error(f.error || 'no answer'), { status: f.status || 0 });
      return structuredClone(fn());
    };
    return { db, api: {
      listRules: () => answer('listRules', () => db.rules),
      listAlerts: (_, since) => answer('listAlerts', () => db.alerts.filter((a) => !since || a.detected_at >= since)),
      createRule: (_, r) => answer('createRule', () => { const rule_id = `n${db.rules.length + 1}`; db.rules.push({ name: '', ...r, rule_id }); return { rule_id }; }),
      deleteRule: (_, id) => answer('deleteRule', () => { db.rules = db.rules.filter((r) => r.rule_id !== id); return null; }),
      backtest: (_, id) => wait(500).then(() => answer('backtest', () => PAST[id] || [])),
      ready: () => answer('ready', () => db.feed),
    } };
  }

  const EUR = { symbols: ['EUR/USD'], condition: { left: price, op: 'crosses_above', right: value(1.085) } };
  const down = { status: 0 };
  // key → what is different in the engine (before), and what the trader did (after)
  const STATES = {
    'desk-enter': { title: 'Первый вход', user: '' },
    desk: { title: 'Рабочий стол' },
    'desk-loading': { title: 'Загрузка', before: (db) => { db.fault.listRules = 'hang'; }, hang: true },
    'desk-empty': { title: 'Нет ничего', before: (db) => { db.rules = []; db.alerts = []; } },
    'alerts-empty': { title: 'Правила есть, алертов нет', before: (db) => { db.alerts = []; } },
    'rules-empty': { title: 'Алерты есть, правил нет', before: (db) => { db.rules = []; } },
    'desk-offline': { title: 'Движок не отвечает', before: (db) => { db.fault.all = down; } },
    'desk-stale': { title: 'Связь пропала', after: (d, db) => { db.fault.all = down; return d.tick(); } },
    'desk-feed-down': { title: 'Нет потока цен', before: (db) => { db.feed = 'not ready: feed'; } },
    'alert-live': { title: 'Сработало при открытом столе', after: async (d, db) => { await wait(900); db.alerts.push(btc(`l${Date.now()}`, 0, 101612.25, 60.44, 101590.1)); return d.tick(); } },
    'alert-burst': { title: 'Сразу много алертов', after: (d, db) => { for (let i = 0; i < 14; i++) db.alerts.push(btc(`b${i}`, 0.01 * i, 101600 + i * 3, 60 + i / 10, 101590)); return d.tick(); } },
    'alert-detail': { title: 'Алерт', after: (d) => d.openAlert('a9') },
    'alert-detail-news': { title: 'Алерт: новость', before: (db) => { db.rules.push({ rule_id: 'r7', name: 'Apple press releases', symbols: ['AAPL'], condition: { news: {} } }); db.alerts.push(NEWS); }, after: (d) => d.openAlert('n1') },
    'alert-deleted-rule': { title: 'Алерт удалённого правила', after: (d) => d.openAlert('a3') },
    'alerts-filtered': { title: 'Поиск по алертам и правилам', after: (d) => d.search('btc') },
    'rule-new': { title: 'Новое правило', after: (d) => d.openForm() },
    'rule-new-filled': { title: 'Заполнено', after: (d) => d.openForm(EUR) },
    'rule-symbol-unlisted': { title: 'Символа нет в списке', after: (d) => d.openForm({ ...EUR, symbols: ['EURUSD'] }) },
    'rule-group': { title: 'Два условия', after: (d) => d.openForm({ ...EUR, condition: { all: [EUR.condition, { left: ind('rsi', '5min', { time_period: 14 }), op: 'lt', right: value(40) }] } }) },
    'rule-indicator-line': { title: 'Линия индикатора', after: (d) => d.openForm({ symbols: ['BTC/USD'], condition: { left: ind('macd', '1h', {}), op: 'crosses_above', right: ind('macd', '1h', { output: 'macd_signal' }) } }) },
    'rule-daily': { title: 'Дневное правило', after: (d) => d.openForm({ symbols: ['AAPL', 'MSFT', 'NVDA'], condition: { left: ind('rsi', '1day', { time_period: 14 }), op: 'lt', right: value(30) } }) },
    'rule-fundamental': { title: 'С фундаменталом', after: (d) => d.openForm({ symbols: ['AAPL', 'MSFT', 'NVDA'], condition: { all: [{ left: ind('rsi', '1day', { time_period: 14 }), op: 'lt', right: value(30) }, { left: { field: PE }, op: 'lt', right: value(25) }] } }) },
    'rule-field-path': { title: 'Поле по пути', after: (d) => d.openForm({ symbols: ['AAPL'], condition: { left: { field: 'income_statement.income_statement.1.sales' }, op: 'gt', right: value(90000000000) } }) },
    'rule-earnings': { title: 'Сюрприз в отчёте', after: (d) => d.openForm({ symbols: ['NVDA'], condition: { left: { field: 'earnings.earnings.0.surprise_prc' }, op: 'gt', right: value(5) } }) },
    'rule-mixed': { title: 'Несовместимые условия', after: (d) => d.openForm({ symbols: ['AAPL'], condition: { all: [{ left: ind('rsi', '5min', { time_period: 14 }), op: 'lt', right: value(40) }, { left: { field: PE }, op: 'lt', right: value(25) }] } }) },
    'rule-new-error': { title: 'Движок отказал', before: (db) => { db.fault.createRule = { status: 400, error: 'condition.left.indicator.time_period: 14.5 is not a whole number' }; }, after: (d) => { d.openForm({ symbols: ['BTC/USD'], condition: { left: ind('rsi', '5min', { time_period: 14.5 }), op: 'lt', right: value(40) } }); return d.submit(); } },
    'rule-create-failed': { title: 'Нет ответа на создание', before: (db) => { db.fault.createRule = down; }, after: (d) => { d.openForm(EUR); return d.submit(); } },
    'rule-created': { title: 'Создано', after: (d) => { d.openForm(EUR); return d.submit(); } },
    'rule-detail': { title: 'Страница правила', after: (d) => d.openRule('r2') },
    'backtest-unavailable': { title: 'Бэктест невозможен', after: (d) => d.openRule('r3') },
    'backtest-running': { title: 'Бэктест идёт', before: (db) => { db.fault.backtest = 'hang'; }, after: (d) => { d.openRule('r1'); d.runBacktest(); } },
    'backtest-result': { title: 'Результат', after: (d) => { d.openRule('r1'); return d.runBacktest(); } },
    'backtest-empty': { title: 'Ни разу не сработало', after: (d) => { d.openRule('r6'); return d.runBacktest(); } },
    'backtest-failed': { title: 'Бэктест не выполнен', before: (db) => { db.fault.backtest = { status: 503, error: 'market data is unavailable' }; }, after: (d) => { d.openRule('r1'); return d.runBacktest(); } },
    'rule-delete-confirm': { title: 'Подтверждение удаления', after: (d) => { d.openRule('r2'); d.askDelete('r2'); } },
    'rule-deleted': { title: 'Удалено', after: (d) => { d.openRule('r2'); d.askDelete('r2'); return press('.td-ask .btn-danger'); } },
    'rule-delete-failed': { title: 'Удалить не вышло', before: (db) => { db.fault.deleteRule = down; }, after: (d) => { d.openRule('r2'); d.askDelete('r2'); return press('.td-ask .btn-danger'); } },
  };
  const press = (sel) => { rig.root.querySelector(sel)?.click(); return wait(500); };

  // the rig's own strip: which state of the cards is on show; not part of the product
  const box = rig.root.querySelector('[data-desk]');
  const strip = document.createElement('label');
  strip.className = 'mock-state';
  const pick = document.createElement('select');
  for (const k of states) pick.append(new Option(`${STATES[k].title} · ${k}`, k));
  strip.append('Состояние макета', pick);
  const stage = document.createElement('div');
  stage.className = 'mock-stage';
  box.replaceChildren(strip, stage);
  let desk = null;
  async function show(key) {
    desk?.stop();
    pick.value = key; box.dataset.state = key;
    const s = STATES[key], { db, api } = engine();
    s.before?.(db);
    const m = new Map([['user', s.user ?? 'trader-7'], ['trader-7:names', { r0: 'Cable above 1.27' }], ['trader-7:seen', ago(60)]]);
    const mount = document.createElement('div');
    mount.className = 'mock-stage'; stage.replaceChildren(mount);
    desk = window.createDesk(mount, api, { store: { get: (k) => m.get(k), set: (k, v) => m.set(k, v) } });
    const mine = desk;
    if (s.hang) return;
    await desk.ready;
    if (mine === desk) await s.after?.(desk, db);
  }
  pick.onchange = () => show(pick.value);
  window.mockShow = show;
  return show(first || states[0]);
};
