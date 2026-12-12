// The desk: one page with alerts and rules; a rule's page, the rule form and an alert's detail open over it.
// No framework and no build. It talks only to `api` (httpApi below, or the rig's mock), so the mockup is the real UI.
// All text goes in through textContent: rule names and symbols are typed by anybody who knows a user id.
window.createDesk = function createDesk(root, api, { store = memoryStore(), pollMs = 1500, overlapMs = 10_000, toast } = {}) {
  // ---------- small helpers ----------
  const el = (tag, props = {}, ...kids) => {
    const n = document.createElement(tag);
    for (const [k, v] of Object.entries(props || {})) {
      if (v == null || v === false) continue;
      if (k.startsWith('on')) n.addEventListener(k.slice(2), v);
      else if (k === 'class') n.className = v;
      else if (k === 'value') n.value = v;
      else n.setAttribute(k, v === true ? '' : v);
    }
    n.append(...kids.flat(Infinity).filter((x) => x != null && x !== false));
    return n;
  };
  const ICONS = {
    home: 'M10 1 0 10h3v9h5v-6h4v6h5v-9h3z',
    search: 'M8 1a7 7 0 1 0 4.200 12.600l5 5 1.400-1.400-5-5A7 7 0 0 0 8 1zm0 2a5 5 0 1 1 0 10A5 5 0 0 1 8 3z',
    trash: 'M7 1h6l1 2h4v2H2V3h4zM3.500 6.500h13L15.500 19h-11z',
    bell: 'M10 0a2 2 0 0 0-2 2v.6C5 3.500 3 6 3 9v5l-2 2v1h18v-1l-2-2V9c0-3-2-5.500-5-6.400V2a2 2 0 0 0-2-2zM8 18a2 2 0 0 0 4 0z',
    close: 'M3.400 2 2 3.400 8.600 10 2 16.600 3.400 18 10 11.400 16.600 18 18 16.600 11.400 10 18 3.400 16.600 2 10 8.600z',
  };
  const icon = (name) => {
    const s = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
    s.setAttribute('viewBox', '0 0 20 20'); s.setAttribute('aria-hidden', 'true'); s.setAttribute('class', 'ico');
    const p = document.createElementNS('http://www.w3.org/2000/svg', 'path');
    p.setAttribute('d', ICONS[name]); s.append(p);
    return s;
  };
  const btn = (text, onclick, cls = 'btn-outline', props = {}) => el('button', { type: 'button', class: `btn ${cls}`, onclick, ...props }, text);
  const link = (text, onclick, props = {}) => el('button', { type: 'button', class: 'link', onclick, ...props }, text);
  const note = (tone, ...kids) => el('div', { class: 'note', 'data-tone': tone }, ...kids);
  const plural = (n, one, many = `${one}s`) => `${n} ${n === 1 ? one : many}`;

  // ---------- the rule language, in a trader's words ----------
  const OPS = [['crosses_above', 'crosses above'], ['crosses_below', 'crosses below'], ['gt', 'is above'], ['gte', 'is at or above'], ['lt', 'is below'], ['lte', 'is at or below']];
  const opText = (op) => OPS.find(([k]) => k === op)?.[1] || op;
  const INTERVALS = [['1min', '1 min'], ['5min', '5 min'], ['1h', '1 hour'], ['1day', '1 day']];
  const ivText = (iv) => INTERVALS.find(([k]) => k === iv)?.[1] || iv;
  // The six the engine computes itself; they work on every interval.
  const INDICATORS = {
    rsi: { title: 'RSI', params: { time_period: 14 } },
    sma: { title: 'SMA', params: { time_period: 20 } },
    ema: { title: 'EMA', params: { time_period: 20 } },
    macd: { title: 'MACD', params: { fast_period: 12, slow_period: 26, signal_period: 9 }, lines: [['macd', 'MACD line'], ['macd_signal', 'Signal line'], ['macd_hist', 'Histogram']] },
    bbands: { title: 'Bollinger Bands', params: { time_period: 20, sd: 2 }, lines: [['upper_band', 'Upper band'], ['middle_band', 'Middle band'], ['lower_band', 'Lower band']] },
    roc: { title: 'ROC', params: { time_period: 9 } },
  };
  const PARAM_TEXT = { time_period: 'Period', fast_period: 'Fast', slow_period: 'Slow', signal_period: 'Signal', sd: 'Deviations' };
  const FIELDS = [
    ['statistics.valuations_metrics.trailing_pe', 'P/E, trailing'],
    ['statistics.valuations_metrics.forward_pe', 'P/E, forward'],
    ['statistics.valuations_metrics.peg_ratio', 'PEG ratio'],
    ['statistics.valuations_metrics.price_to_book_mrq', 'Price to book'],
    ['statistics.valuations_metrics.market_capitalization', 'Market cap'],
    ['earnings.earnings.0.surprise_prc', 'Latest earnings surprise (%)'],
    ['earnings.earnings.0.eps_actual', 'Latest EPS'],
    ['income_statement.income_statement.0.sales', 'Sales, latest report'],
  ];
  const fieldText = (path) => FIELDS.find(([p]) => p === path)?.[1] || path;
  const isSurprise = (path) => /^earnings\.earnings\.0\.surprise_prc$/.test(path);
  const SYMBOLS = [
    ['EUR/USD', 'Euro / US Dollar', 'Forex'], ['GBP/USD', 'British Pound / US Dollar', 'Forex'], ['USD/JPY', 'US Dollar / Japanese Yen', 'Forex'],
    ['USD/CHF', 'US Dollar / Swiss Franc', 'Forex'], ['AUD/USD', 'Australian Dollar / US Dollar', 'Forex'], ['XAU/USD', 'Gold Spot / US Dollar', 'Commodity'],
    ['BTC/USD', 'Bitcoin / US Dollar', 'Crypto'], ['ETH/USD', 'Ethereum / US Dollar', 'Crypto'], ['SOL/USD', 'Solana / US Dollar', 'Crypto'],
    ['AAPL', 'Apple Inc', 'Stock'], ['MSFT', 'Microsoft Corp', 'Stock'], ['NVDA', 'NVIDIA Corp', 'Stock'], ['TSLA', 'Tesla Inc', 'Stock'],
    ['AMZN', 'Amazon.com Inc', 'Stock'], ['GOOGL', 'Alphabet Inc', 'Stock'], ['META', 'Meta Platforms Inc', 'Stock'], ['AMD', 'Advanced Micro Devices', 'Stock'],
    ['SPY', 'SPDR S&P 500 ETF', 'ETF'], ['QQQ', 'Invesco QQQ Trust', 'ETF'],
  ];
  const listed = (s) => s.startsWith('EVAL:') || SYMBOLS.some(([k]) => k === s);

  const num = (v) => (typeof v === 'number' ? String(Number(v.toPrecision(10))) : String(v)); // for inputs
  const said = (v) => (typeof v === 'number' ? v.toLocaleString('en-US', { maximumSignificantDigits: 12 }) : String(v)); // a threshold in a sentence
  const shown = (v) => {
    if (typeof v !== 'number') return v == null ? 'no value' : String(v);
    return v.toLocaleString('en-US', Math.abs(v) < 1 ? { maximumSignificantDigits: 6 } : { maximumFractionDigits: Math.abs(v) >= 1000 ? 2 : 5 });
  };
  // Every parameter that is not the usual one is spelled out, so two different rules never read the same.
  function indicatorText({ name, interval, output, ...params }) {
    const spec = INDICATORS[name];
    const main = spec ? Object.keys(spec.params) : ['time_period'];
    const numbers = main.map((k) => params[k] ?? spec?.params[k]).filter((x) => x != null).map(num).join('/');
    const line = spec?.lines ? spec.lines.find(([k]) => k === (output || spec.lines[0][0]))?.[1].toLowerCase() : output?.replaceAll('_', ' ');
    const usual = (k, v) => (k === 'series_type' ? v === 'close' : k === 'ma_type' && name === 'bbands' && String(v).toUpperCase() === 'SMA');
    const extra = Object.entries(params).filter(([k, v]) => !main.includes(k) && k !== 'series_type' && !usual(k, v)).map(([k, v]) => `${k.replaceAll('_', ' ')} ${num(v)}`);
    const of = params.series_type && params.series_type !== 'close' ? `of ${params.series_type}` : '';
    return [spec?.title || name.toUpperCase(), numbers, line && line !== 'macd line' && line !== name ? line : '', of, `(${[ivText(interval), ...extra].join(', ')})`].filter(Boolean).join(' ');
  }
  function operandText(o) {
    if ('value' in o) return said(o.value);
    if ('price' in o) return 'price';
    if ('field' in o) return fieldText(o.field);
    if ('indicator' in o) return indicatorText(o.indicator);
    return JSON.stringify(o);
  }
  const compText = (c) => `${operandText(c.left)} ${opText(c.op)} ${operandText(c.right)}`;
  const newsText = (c) => `has fresh news${c.news?.max_age_hours ? `, also from the ${num(c.news.max_age_hours)} hours before the rule was made` : ''}`;
  function condText(c, nested = false) {
    const list = c.all || c.any;
    if (list) { const t = list.map((x) => condText(x, true)).join(c.all ? ' and ' : ' or '); return nested && list.length > 1 ? `(${t})` : t; }
    return 'news' in c ? newsText(c) : compText(c);
  }
  function operands(c, out = []) {
    const list = c.all || c.any;
    if (list) list.forEach((x) => operands(x, out));
    else if ('news' in c) out.push({ news: c.news });
    else out.push(c.left, c.right);
    return out;
  }
  const intraday = (o) => !!o.indicator && o.indicator.interval !== '1day';
  const dailyOnly = (o) => 'news' in o || 'field' in o || (!!o.indicator && o.indicator.interval === '1day');
  // The same inference as the engine: price fits both, the rest decides.
  function classOf(c) {
    const ops = operands(c), s = ops.some(intraday), d = ops.some(dailyOnly);
    return s && d ? 'mixed' : d ? 'daily' : 'stream';
  }
  const pace = (cls) => (cls === 'daily' ? 'checked once per closed daily candle' : 'checked on every tick');
  const needsNews = (c) => (c.all ? c.all.some(needsNews) : c.any ? c.any.every(needsNews) : 'news' in c);
  const someSymbols = (r) => r.symbols.slice(0, 3).join(', ') + (r.symbols.length > 3 ? ` +${r.symbols.length - 3}` : '');
  const titleOf = (r) => r.name || `${someSymbols(r)} ${condText(r.condition)}`;
  const capital = (t) => t[0].toUpperCase() + t.slice(1);
  const rowTitle = (r) => r.name || capital(condText(r.condition)); // where the symbols already stand beside it
  // An alert's `values` keys are the engine's: price, rsi(5min,series_type=close,time_period=14), earnings.earnings.0.…
  function keyText(key) {
    const m = /^([^(.]+)(?:\.([^(]+))?\(([^,)]+)(?:,(.*))?\)$/.exec(key);
    if (!m) return key === 'price' ? 'Price' : fieldText(key);
    const ind = { name: m[1], interval: m[3] };
    if (m[2] && m[2] !== '*') ind.output = m[2];
    for (const p of (m[4] || '').split(',')) { const [k, v] = p.split('='); if (k) ind[k] = Number.isNaN(Number(v)) ? v : Number(v); }
    return indicatorText(ind);
  }
  // Only operands: the engine also puts service values there (feed_time) and the texts of a news alert.
  const isOperand = (k) => k === 'price' || (!k.startsWith('news') && (/^[^(]+\(.+\)$/.test(k) || k.includes('.')));
  function valueRows(values, rule) {
    const keys = Object.keys(values || {}).filter(isOperand), limits = [...keys.map((k) => values[k]), ...(rule ? operands(rule.condition).filter((o) => 'value' in o).map((o) => o.value) : [])];
    // A value rounded to the very threshold it passed would contradict the rule.
    const exact = (v) => (typeof v === 'number' && limits.some((x) => x !== v && shown(x) === shown(v)) ? v.toLocaleString('en-US', { maximumSignificantDigits: 15 }) : shown(v));
    const rows = keys.map((k) => [keyText(k), exact(values[k])]);
    const have = new Set(rows.map(([k]) => k.toLowerCase()));
    for (const o of rule ? operands(rule.condition) : []) { // the engine leaves out an operand that had no value
      if ('value' in o || 'news' in o) continue;
      const i = o.indicator; // the engine adds its defaults to the key of an indicator we have no list for
      if (i && !INDICATORS[i.name] && keys.some((k) => k.split(/[.(]/)[0] === i.name && k.includes(`(${i.interval}`) && (!i.output || k.includes(`.${i.output}(`)))) continue;
      const t = operandText(o);
      if (!have.has(t.toLowerCase())) { have.add(t.toLowerCase()); rows.push([capital(t), 'no value']); }
    }
    return rows.sort(([a], [b]) => (b === 'Price') - (a === 'Price'));
  }

  // ---------- time ----------
  const zone = () => Intl.DateTimeFormat('en-GB', { timeZoneName: 'short' }).formatToParts(new Date()).find((p) => p.type === 'timeZoneName')?.value || '';
  const day = (iso) => new Date(iso.length === 10 ? `${iso}T00:00:00Z` : iso).toLocaleDateString('en-GB', { day: 'numeric', month: 'short', year: 'numeric', timeZone: 'UTC' });
  const today = () => new Date().toDateString();
  const clock = (d) => new Date(d).toLocaleTimeString('en-GB', { hour: '2-digit', minute: '2-digit', second: '2-digit' });
  const when = (iso) => { const d = new Date(iso); return d.toDateString() === new Date().toDateString() ? clock(d) : `${d.toLocaleDateString('en-GB', { day: 'numeric', month: 'short' })}, ${clock(d).slice(0, 5)}`; };
  const since = (t) => (new Date(t).toDateString() === today() ? clock(t).slice(0, 5) : when(t));
  const full = (iso) => `${new Date(iso).toLocaleDateString('en-GB', { day: 'numeric', month: 'short', year: 'numeric' })}, ${clock(iso)} ${zone()}`;
  const lag = (a) => { const s = (Date.parse(a.detected_at) - Date.parse(a.triggered_at)) / 1000; return s >= 0 && s < 60 && !isNews(a) && !isDaily(a) ? `${s.toFixed(2)} s` : ''; };
  const ruleOf = (id) => S.rules.find((r) => r.rule_id === id);
  const isNews = (a) => typeof a.values?.title === 'string';
  function isDaily(a) {
    if (isNews(a)) return false;
    const r = ruleOf(a.rule_id);
    return r ? classOf(r.condition) === 'daily' : /T00:00:00(\.0+)?Z$/.test(a.triggered_at) && !('feed_time' in (a.values || {}) || 'received_at' in (a.values || {}));
  }
  const firedAt = (a) => (isDaily(a) ? `${day(a.triggered_at.slice(0, 10))}, daily` : when(a.triggered_at));
  const ruleTitle = (id) => { const r = ruleOf(id); return r ? rowTitle(r) : S.names[id] ? `${S.names[id]} (deleted)` : 'Deleted rule'; };

  // ---------- state ----------
  const S = { user: store.get('user') || '', rules: [], alerts: [], names: {}, fresh: new Set(), seen: '', loaded: false, down: null, lastOk: null, feed: '', query: '', limit: 12, drawer: null, gone: new Set(), open: new Set(), draft: null };
  const saved = (k) => store.get(`${S.user}:${k}`);
  const save = (k, v) => store.set(`${S.user}:${k}`, v);
  const baseTitle = document.title;
  let generation = 0, timer = null, busy = null, seenTimer = null, beat = 0, edits = 0, pressed = false, owed = false, owedDrawer = false, paintedOn = '';
  const alive = () => root.isConnected;
  const say = (t) => (toast ? toast(t) : flash(t));

  // ---------- frame ----------
  const view = el('div', { class: 'td-scroll' });
  const layer = el('div', { class: 'td-layer', hidden: true });
  const flashes = el('div', { class: 'td-flash', 'aria-live': 'polite' });
  const app = el('div', { class: 'td' }, view, layer, flashes);
  root.replaceChildren(app);
  function flash(text) { const n = el('div', {}, text); flashes.append(n); setTimeout(() => n.remove(), 4000); }

  const userBox = el('div', { class: 'td-user' });
  const search = el('input', { type: 'search', placeholder: 'Search alerts and rules…', 'aria-label': 'Search by symbol or rule name', oninput: (e) => { S.query = e.target.value.trim().toLowerCase(); S.limit = 12; paint(); } });
  const live = el('div', { class: 'td-live', role: 'status' });
  const page = el('main', { class: 'td-page' });
  const desk = el('div', { class: 'app td-app' },
    el('nav', { class: 'app-nav', 'aria-label': 'Sections' }, userBox, el('button', { type: 'button', 'aria-current': 'page', onclick: () => closeDrawer() }, icon('home'), 'Home')),
    el('div', { class: 'app-main' }, el('header', { class: 'app-head td-head' }, el('label', { class: 'td-search' }, icon('search'), search), live), page));

  function paint() {
    if (!S.user) return paintEnter();
    if (view.firstChild !== desk) view.replaceChildren(desk);
    paintedOn = today();
    if (userBox.dataset.user !== S.user) { userBox.dataset.user = S.user; userBox.replaceChildren(el('p', { class: 'app-user', title: S.user }, S.user), link('Switch user', leave)); }
    live.replaceChildren(...liveBadge());
    const unread = S.alerts.filter((a) => S.fresh.has(a.alert_id)).length;
    document.title = unread ? `(${unread}) ${baseTitle}` : baseTitle;
    const y = view.scrollTop, top = view.getBoundingClientRect().top;
    const focus = page.contains(document.activeElement) ? document.activeElement.dataset.key : null;
    const anchor = y > 0 ? [...page.querySelectorAll('[data-key]')].find((n) => n.getBoundingClientRect().top >= top) : null;
    const was = anchor?.getBoundingClientRect().top;
    page.replaceChildren(...pageParts());
    view.scrollTop = y;
    const now = anchor && byKey(anchor.dataset.key);
    if (now) view.scrollTop += now.getBoundingClientRect().top - was; // rows stay where the trader is reading them
    if (focus) byKey(focus)?.focus({ preventScroll: true });
  }
  // An alert may have joined a group since: then its group's row stands for it.
  const byKey = (k) => page.querySelector(`[data-key="${CSS.escape(k)}"]`) || [...page.querySelectorAll('.td-alert')].find((n) => n.ids.includes(k));
  // A repaint between press and release would swallow the click, so one that comes from polling waits for the release.
  const repaint = () => { if (pressed) owed = true; else paint(); };
  const freshen = () => { if (pressed) owedDrawer = true; else freshenDrawer(); };
  // A release may never come (a context menu or another window takes it), so the wait ends by itself.
  const afterPress = [];
  let pressTimer = null;
  function release() {
    clearTimeout(pressTimer);
    if (pressed) setTimeout(() => {
      pressed = false;
      if (!alive()) return;
      for (const f of afterPress.splice(0)) f();
      if (owed) { owed = false; paint(); }
      if (owedDrawer) { owedDrawer = false; freshenDrawer(); }
    });
  }
  app.addEventListener('pointerdown', (e) => {
    if (e.button !== 0 || e.ctrlKey) return;
    pressed = true; clearTimeout(pressTimer); pressTimer = setTimeout(release, 1500);
  });
  for (const ev of ['pointerup', 'pointercancel', 'contextmenu', 'blur']) addEventListener(ev, release);
  function liveBadge() {
    if (S.down && S.lastOk) return [el('span', { class: 'badge', 'data-tone': 'warning' }, `Not live since ${since(S.lastOk)}`)];
    if (S.down) return [el('span', { class: 'badge', 'data-tone': 'warning' }, 'Not connected')];
    if (!S.loaded) return [el('span', { class: 'badge' }, 'Connecting')];
    return S.feed ? [el('span', { class: 'badge', 'data-tone': 'warning' }, 'No live prices')] : [el('span', { class: 'badge', 'data-tone': 'success' }, 'Live')];
  }
  const heading = (...actions) => el('div', { class: 'td-title' }, el('h1', { class: 'page-title' }, 'Alerts'), ...actions.filter(Boolean));
  const newRule = (cls = 'btn-primary') => btn('New rule', () => openForm(), cls, { 'data-key': 'new-rule' });

  function pageParts() {
    if (!S.loaded && S.down) {
      return [heading(), el('div', { class: 'cells' }, el('div', { class: 'cell td-empty' }, el('h2', { class: 'cell-title' }, 'The alert engine does not answer'),
        el('p', {}, 'Your alerts and rules are not shown because they could not be loaded. This page keeps trying.'), btn('Try now', tick)))];
    }
    if (!S.loaded) {
      return [heading(), el('div', { class: 'cells td-panels', 'aria-busy': 'true', 'aria-label': 'Loading alerts and rules' },
        ...[0, 1].map(() => el('div', { class: 'cell' }, ...[60, 90, 75, 85, 70].map((w) => el('div', { class: 'td-bone', style: `width:${w}%` })))))];
    }
    const firedToday = S.alerts.filter((a) => new Date(a.detected_at).toDateString() === today()).length;
    const last = S.alerts[0];
    const empty = !S.rules.length && !S.alerts.length;
    const out = [heading(empty ? null : newRule())];
    if (S.down) out.push(note('warning', `No answer from the engine since ${since(S.lastOk)}. What you see may be out of date; missed alerts will appear once it is back.`));
    else if (S.feed) out.push(note('warning', 'Prices are not arriving now, so intraday rules cannot fire. Daily rules are not affected.'));
    if (S.twins > 1) out.push(note('warning', `The connection sent your rule more than once: ${S.twins} identical rules are being watched, and each one fires. Delete the ones you do not need.`, link('Dismiss', () => { S.twins = 0; paint(); })));
    if (empty) return [...out, emptyDesk()];
    out.push(
      el('div', { class: 'cells td-stats' },
        stat(firedToday, 'Fired today'), stat(S.rules.length, S.rules.length === 1 ? 'Rule watched' : 'Rules watched'),
        el('div', { class: 'cell' }, el('p', { class: 'cell-title' }, last ? last.symbol : 'Nothing yet'), el('p', { class: 'td-dim' }, last ? `Last alert, ${firedAt(last)}` : 'Last alert'))),
      el('div', { class: 'cells td-panels' }, alertsPanel(), rulesPanel()));
    return out;
  }
  const stat = (n, label) => el('div', { class: 'cell' }, el('p', { class: 'stat' }, String(n)), el('p', { class: 'td-dim' }, label));

  const EXAMPLES = [
    { title: 'EUR/USD breakout with low RSI', rule: { name: 'EUR/USD breakout with low RSI', symbols: ['EUR/USD'], condition: { all: [{ left: { price: {} }, op: 'crosses_above', right: { value: 1.085 } }, { left: { indicator: { name: 'rsi', interval: '5min', time_period: 14 } }, op: 'lt', right: { value: 40 } }] } } },
    { title: 'AAPL oversold on the daily chart', rule: { name: 'AAPL oversold', symbols: ['AAPL'], condition: { left: { indicator: { name: 'rsi', interval: '1day', time_period: 14 } }, op: 'lt', right: { value: 30 } } } },
  ];
  const emptyDesk = () => el('div', { class: 'cells' }, el('div', { class: 'cell td-empty' }, icon('bell'),
    el('h2', { class: 'cell-title' }, 'No rules yet'),
    el('p', {}, 'A rule names symbols and a condition. When the condition becomes true for a symbol, you get one alert here.'), newRule(),
    el('p', { class: 'td-dim' }, 'Or start from an example:'),
    el('div', { class: 'td-examples' }, ...EXAMPLES.map((x) => btn(x.title, () => openForm(x.rule, { example: true }), 'btn-outline btn-sm'))),
    el('p', { class: 'td-dim' }, `You are looking at “${S.user}”. Expected something here? `, link('Switch user', leave))));

  const hit = (...texts) => !S.query || texts.some((t) => t.toLowerCase().includes(S.query));
  // Firings of one rule on one symbol within a minute of each other make one row with a count.
  function bundles(list) {
    const out = [], open = new Map(), place = new Map(list.map((a, i) => [a, i]));
    for (const a of list) {
      const k = JSON.stringify([a.rule_id, a.symbol]), b = open.get(k); // several symbols may be firing in turn
      if (b && !isNews(a) && Date.parse(b.at(-1).detected_at) - Date.parse(a.detected_at) < 60_000) b.push(a);
      else { const n = [a]; open.set(k, n); out.push(n); }
    }
    return out.flatMap((b) => (b.length > 2 ? [b] : b.map((a) => [a]))).sort((x, y) => place.get(x[0]) - place.get(y[0]));
  }
  const valueLine = ([k, v]) => el('small', { class: 'td-kv' }, el('span', {}, k), el('span', { class: 'num' }, v));
  function alertRow(a, key = a.alert_id) {
    const [first] = valueRows(a.values, ruleOf(a.rule_id));
    const row = el('button', { type: 'button', class: 'td-row td-alert', 'data-key': key, 'data-new': S.fresh.has(a.alert_id), onclick: () => openAlert(a.alert_id) },
      el('span', { class: 'ticker', title: a.symbol }, a.symbol),
      el('span', { class: 'td-main' }, el('b', {}, isNews(a) ? 'New press release' : ruleTitle(a.rule_id)), isNews(a) ? el('small', {}, a.values.title) : first ? valueLine(first) : null),
      el('time', { datetime: a.triggered_at }, firedAt(a)));
    row.ids = [a.alert_id];
    return row;
  }
  function bundleRow(b) {
    const key = `bundle-${b.at(-1).alert_id}`, open = S.open.has(key), [first] = valueRows(b[0].values, ruleOf(b[0].rule_id));
    const head = el('button', { type: 'button', class: 'td-row td-alert', 'data-key': key, 'aria-expanded': String(open), 'data-new': b.some((a) => S.fresh.has(a.alert_id)), onclick: () => { if (open) S.open.delete(key); else S.open.add(key); paint(); } },
      el('span', { class: 'ticker', title: b[0].symbol }, b[0].symbol),
      el('span', { class: 'td-main' }, el('b', {}, ruleTitle(b[0].rule_id)), el('small', {}, `Fired ${b.length} times, ${open ? 'hide' : 'show all'}`, first ? ['. Latest ', el('span', { class: 'num' }, first[1])] : null)),
      el('time', { datetime: b[0].triggered_at }, firedAt(b[0])));
    head.ids = b.map((a) => a.alert_id);
    return el('li', { class: open ? 'td-bundle' : null }, head, open ? b.map((a) => alertRow(a)) : null);
  }
  function clearSearch() { search.value = ''; S.query = ''; S.limit = 12; }
  function alertsPanel() {
    const all = S.alerts.filter((a) => hit(a.symbol, ruleTitle(a.rule_id), isNews(a) ? a.values.title : ''));
    const unread = all.filter((a) => S.fresh.has(a.alert_id)).length;
    const head = el('div', { class: 'td-panel-head' }, el('h2', { class: 'cell-title' }, 'Fired'), unread ? el('span', { class: 'badge', 'data-tone': 'accent' }, `${unread} new`) : null, unread ? link('Mark as seen', () => { markSeen(all.map((a) => a.alert_id)); paint(); byKey('new-rule')?.focus({ preventScroll: true }); }, { 'data-key': 'seen' }) : null, el('span', { class: 'td-dim td-zone' }, `Times in ${zone()}`));
    const rows = bundles(all), hidden = S.fresh.size - unread;
    const outside = S.query && hidden > 0 ? el('p', { class: 'td-outside' }, `${plural(hidden, 'new alert')} outside this search. `, link('Clear search', () => { clearSearch(); paint(); }, { 'data-key': 'clear-search' })) : null;
    let body;
    if (!S.alerts.length) body = el('div', { class: 'td-none' }, el('p', { class: 'cell-title' }, 'Nothing has fired yet'), el('p', { class: 'td-dim' }, `${plural(S.rules.length, 'rule')} being watched.`));
    else if (!all.length) body = el('div', { class: 'td-none' }, el('p', { class: 'td-dim' }, `No alerts match “${search.value}”.`));
    else body = el('ul', { class: 'td-list' }, ...rows.slice(0, S.limit).map((b) => (b.length > 1 ? bundleRow(b) : el('li', {}, alertRow(b[0])))));
    const below = rows.slice(S.limit).flat(), belowNew = below.filter((a) => S.fresh.has(a.alert_id)).length;
    const more = rows.length > S.limit ? el('div', { class: 'td-more' }, link(`Show more (${below.length}${belowNew ? `, ${belowNew} new` : ''})`, () => { const at = S.limit; S.limit += 24; paint(); page.querySelector('.td-list').children[at]?.querySelector('button').focus({ preventScroll: true }); }, { 'data-key': 'more' })) : null;
    return el('section', { class: 'cell td-panel', 'aria-label': 'Alerts' }, head, outside, body, more);
  }
  const badge = (r) => (classOf(r.condition) === 'daily' ? el('span', { class: 'badge' }, 'Daily') : el('span', { class: 'badge', 'data-tone': 'accent' }, 'Intraday'));
  const tickers = (symbols, max = 3) => el('span', { class: 'td-tickers' }, ...symbols.slice(0, max).map((s) => el('span', { class: 'ticker', title: s }, s)), symbols.length > max ? el('span', { class: 'td-dim' }, `+${symbols.length - max}`) : null);
  function rulesPanel() {
    const all = [...S.rules].reverse().filter((r) => hit(titleOf(r), condText(r.condition), ...r.symbols));
    const head = el('div', { class: 'td-panel-head' }, el('h2', { class: 'cell-title' }, 'Watching'), el('span', { class: 'td-dim' }, S.query ? `${all.length} of ${plural(S.rules.length, 'rule')}` : plural(S.rules.length, 'rule')));
    let body;
    if (!S.rules.length) body = el('div', { class: 'td-none' }, el('p', { class: 'cell-title' }, 'No rules are watching'), el('p', { class: 'td-dim' }, 'Past alerts stay. Nothing new can fire until you add a rule.'), newRule('btn-outline btn-sm'));
    else if (!all.length) body = el('div', { class: 'td-none' }, el('p', { class: 'td-dim' }, `No rules match “${search.value}”.`));
    else {
      body = el('ul', { class: 'td-list' }, ...all.map((r) => {
        const fired = S.alerts.filter((a) => a.rule_id === r.rule_id);
        const added = S.added === r.rule_id;
        return el('li', { class: added ? 'td-added' : null },
          el('button', { type: 'button', class: 'td-row td-rule', 'data-key': `rule-${r.rule_id}`, onclick: () => openRule(r.rule_id) },
            el('span', { class: 'td-line' }, tickers(r.symbols), badge(r), added ? el('span', { class: 'badge', 'data-tone': 'success' }, 'New') : null),
            el('span', { class: 'td-main' }, el('b', {}, rowTitle(r)), r.name ? el('small', {}, condText(r.condition)) : null),
            el('span', { class: 'td-dim' }, fired.length ? `Fired ${plural(fired.length, 'time')}, last ${firedAt(fired[0])}` : 'Not fired yet')),
          added && canTest(r) ? el('div', { class: 'td-after' }, link('Backtest it', () => { openRule(r.rule_id); runBacktest(); }, { 'data-key': 'backtest-it' })) : null);
      }));
    }
    return el('section', { class: 'cell td-panel', 'aria-label': 'Rules' }, head, body);
  }

  // ---------- who ----------
  function paintEnter(error = '') {
    const input = el('input', { class: 'input', id: 'td-user-id', autocomplete: 'username', placeholder: 'For example trader-7', required: true, 'aria-invalid': error ? 'true' : null });
    view.replaceChildren(el('div', { class: 'td-enter' }, el('form', {
      class: 'td-enter-box', onsubmit: (e) => { e.preventDefault(); const u = input.value.trim(); if (!u) paintEnter('Enter a user id'); else if (/^\.{1,2}$/.test(u)) paintEnter('This id cannot be used, choose another'); else enter(u); },
    }, el('h1', { class: 'page-title' }, 'Open your alert desk'),
      el('label', { class: 'field' }, 'User id', input, error ? el('span', { class: 'field-hint td-bad' }, error) : null),
      el('p', { class: 'td-dim' }, 'This is a name, not a password. Anyone who enters it sees and can change the same rules and alerts.'),
      el('button', { type: 'submit', class: 'btn btn-primary' }, 'Open desk'))));
    input.focus({ preventScroll: true });
  }
  function enter(user) {
    store.set('user', user);
    Object.assign(S, { user, rules: [], alerts: [], fresh: new Set(), loaded: false, down: null, lastOk: null, feed: '', query: '', limit: 12, added: null, gone: new Set(), open: new Set(), draft: null, twins: 0 });
    clearTimeout(seenTimer); seenTimer = null; busy = null; beat = 0;
    search.value = '';
    S.names = saved('names') || {};
    S.seen = saved('seen') || '';
    S.seenIds = saved('seenIds') || [];
    generation += 1;
    paint(); start();
  }
  function leave() { stop(); closeDrawer(); clearTimeout(seenTimer); seenTimer = null; S.fresh.clear(); S.draft = null; store.set('user', ''); S.user = ''; document.title = baseTitle; generation += 1; paint(); }

  // ---------- loading and polling ----------
  function takeRules(rules) {
    S.rules = rules.filter((r) => !S.gone.has(r.rule_id));
    for (const r of S.rules) S.names[r.rule_id] = rowTitle(r);
    save('names', S.names);
  }
  function takeAlerts(list) {
    const known = new Set(S.alerts.map((a) => a.alert_id));
    const add = list.filter((a) => !known.has(a.alert_id));
    if (add.length) S.alerts = [...S.alerts, ...add].sort((a, b) => (a.detected_at < b.detected_at ? 1 : a.detected_at > b.detected_at ? -1 : 0));
    if (!S.seen) seenUpTo(S.alerts[0]?.detected_at || '1970'); // only a first visit in this browser has nothing "new since last time"
    for (const a of add) if (a.detected_at > S.seen && !S.seenIds.includes(a.alert_id)) S.fresh.add(a.alert_id);
    return add.length > 0;
  }
  function seenUpTo(t) { if (t > S.seen) { S.seen = t; save('seen', t); } }
  function markSeen(ids) {
    for (const id of ids) S.fresh.delete(id);
    // What is saved is one moment, so it never passes an alert that is still new.
    const oldest = S.alerts.findLast((a) => S.fresh.has(a.alert_id));
    const upTo = oldest ? S.alerts.find((a) => a.detected_at < oldest.detected_at) : S.alerts[0];
    if (upTo) seenUpTo(upTo.detected_at);
    S.seenIds = S.alerts.filter((a) => a.detected_at > S.seen && !S.fresh.has(a.alert_id)).map((a) => a.alert_id);
    save('seenIds', S.seenIds);
  }
  function newOnShow() {
    if (S.drawer || !document.hasFocus() || document.hidden) return [];
    const box = view.getBoundingClientRect();
    return [...page.querySelectorAll('.td-alert[data-new]')].filter((n) => { const b = n.getBoundingClientRect(), mid = (b.top + b.bottom) / 2; return mid > box.top && mid < box.bottom; }).flatMap((n) => n.ids).filter((id) => S.fresh.has(id));
  }
  // An alert stops being new once its row has been on show, in a focused window, for a few seconds.
  function watchFocus() {
    const ids = newOnShow();
    if (!ids.length) { clearTimeout(seenTimer); seenTimer = null; return; }
    if (seenTimer) return;
    seenTimer = setTimeout(() => {
      seenTimer = null;
      if (!alive()) return;
      const still = new Set(newOnShow()), seen = ids.filter((id) => still.has(id));
      if (seen.length) { markSeen(seen); repaint(); }
      watchFocus();
    }, 5000);
  }
  async function tick() {
    if (busy === generation || !S.user) return;
    const gen = generation, made = edits, user = S.user;
    busy = gen;
    const was = `${S.loaded}|${S.down}`;
    let changed = false, read = false;
    try {
      // Ask again for the last ten seconds and drop what is already here: an alert saved late is not missed.
      const since = S.alerts[0] ? new Date(Date.parse(S.alerts[0].detected_at) - overlapMs).toISOString() : '';
      const slow = !S.loaded || beat % 10 === 0;
      if (slow) api.ready().then((feed) => { if (gen === generation && feed !== S.feed) { S.feed = feed; if (S.loaded) repaint(); } }, () => {});
      let [alerts, rules] = await Promise.all([api.listAlerts(user, S.loaded ? since : ''), slow || (S.drawer?.F || S.draft)?.unknown ? api.listRules(user) : null]);
      if (gen !== generation) return;
      // An alert of a rule not known here: read the rules again before calling the rule deleted.
      const ids = new Set((rules || S.rules).map((x) => x.rule_id));
      const strange = alerts.filter((a) => !ids.has(a.rule_id) && !S.gone.has(a.rule_id) && !S.alerts.some((x) => x.alert_id === a.alert_id));
      if (strange.length) {
        rules = await api.listRules(user);
        if (gen !== generation) return;
        for (const a of strange) if (!rules.some((x) => x.rule_id === a.rule_id)) S.gone.add(a.rule_id);
      }
      if (rules && made === edits) { // an answer asked for before a create or delete would bring the old list back
        changed = JSON.stringify(rules) !== JSON.stringify(S.rules);
        takeRules(rules); read = true;
      }
      changed = takeAlerts(alerts) || changed;
      S.loaded = true; S.down = null; S.lastOk = Date.now();
      beat = made === edits ? beat + 1 : 0;
    } catch (e) {
      if (gen === generation) { S.down = e.message || 'no answer'; beat = 0; }
    } finally { if (busy === gen) busy = null; }
    if (gen !== generation || !alive()) return;
    const night = paintedOn !== today(); // past midnight the same times need a date
    if (changed || night || was !== `${S.loaded}|${S.down}`) repaint();
    if (changed || night) freshen();
    if (read) layer.querySelector('.td-ask')?.settle?.();
    (S.drawer?.F || S.draft)?.arrived?.();
    watchFocus();
  }
  function start() { stop(); timer = ticker(pollMs, () => { if (!alive()) return stop(); tick(); }); return tick(); }
  function stop() { timer?.(); timer = null; }
  for (const ev of ['focus', 'blur', 'visibilitychange']) addEventListener(ev, () => alive() && watchFocus());

  // ---------- drawer: everything that opens over the desk ----------
  let opener = null, openerKey = null;
  function openDrawer(kind, data, label, wide) {
    if (!S.drawer) { opener = document.activeElement; openerKey = opener?.dataset?.key; }
    S.drawer = { kind, opener: null, ...data };
    const body = el('div', { class: 'td-drawer-body' });
    const box = el('section', { class: 'td-drawer', 'data-wide': wide, role: 'dialog', 'aria-modal': 'true', 'aria-label': label, tabindex: '-1' },
      el('button', { type: 'button', class: 'td-x', 'aria-label': 'Close', onclick: () => closeDrawer() }, icon('close')), body);
    layer.replaceChildren(el('div', { class: 'td-scrim', onclick: () => closeDrawer() }), box);
    layer.hidden = false;
    Object.assign(S.drawer, { body, box });
    box.focus();
    return body;
  }
  function closeDrawer() {
    const d = S.drawer;
    if (!d) return;
    if (d.F?.dirty?.()) S.draft = d.F; // a slip of the hand does not cost the trader a filled form
    S.drawer = null; layer.hidden = true; layer.replaceChildren();
    (opener?.isConnected ? opener : openerKey && byKey(openerKey))?.focus?.();
    opener = null;
  }
  function backTo(prev) { S.drawer = prev; layer.querySelector('.td-drawer').replaceWith(prev.box); freshenDrawer(); (prev.from?.isConnected ? prev.from : prev.box).focus(); }
  // What is open over the desk follows the data too.
  function freshenDrawer() {
    const d = S.drawer;
    if (d?.kind === 'alert' && d.hadRule && !ruleOf(S.alerts.find((a) => a.alert_id === d.id)?.rule_id)) return openAlert(d.id);
    if (d?.kind !== 'rule') return;
    if (ruleOf(d.id)) d.paintFired(); else ruleGone();
  }
  function ruleGone() {
    layer.querySelector('.td-ask')?.remove();
    S.drawer.kind = 'gone';
    S.drawer.body.replaceChildren(el('h2', { class: 'page-title' }, 'This rule was deleted'), el('p', {}, 'It no longer fires. Its past alerts stay on the desk.'), btn('Close', closeDrawer, 'btn-outline td-start'));
    S.drawer.box.focus();
  }
  // On the document: a redraw may take the focused button away, and Escape and Tab must still work.
  document.addEventListener('keydown', (e) => {
    if (!alive() || layer.hidden || e.defaultPrevented) return;
    if (e.key === 'Escape') { e.stopPropagation(); const ask = layer.querySelector('.td-ask'); if (ask) ask.cancel(); else if (S.drawer?.back) backTo(S.drawer.back); else closeDrawer(); }
    const group = e.target.closest?.('[role=radiogroup]');
    if (group && /^Arrow/.test(e.key)) {
      e.preventDefault();
      const all = [...group.children], next = all[(all.indexOf(e.target) + (/Right|Down/.test(e.key) ? 1 : -1) + all.length) % all.length];
      next.focus(); next.click();
    }
    if (e.key !== 'Tab') return;
    const scope = layer.querySelector('.td-ask') || layer.querySelector('.td-drawer');
    const f = [...scope.querySelectorAll('button, input, select, a[href]')].filter((n) => !n.disabled && n.offsetParent);
    if (!f.length) return;
    if (!scope.contains(document.activeElement)) { e.preventDefault(); f[0].focus(); } else if (e.shiftKey && document.activeElement === f[0]) { e.preventDefault(); f.at(-1).focus(); } else if (!e.shiftKey && document.activeElement === f.at(-1)) { e.preventDefault(); f[0].focus(); }
  });

  // ---------- an alert ----------
  const pairs = (rows) => el('dl', { class: 'td-pairs' }, ...rows.flatMap(([k, v, mono]) => [el('dt', {}, k), el('dd', { class: mono ? 'num' : null }, v)]));
  function openAlert(id, back = null) {
    const a = S.alerts.find((x) => x.alert_id === id);
    if (!a) return;
    const r = ruleOf(a.rule_id), news = isNews(a);
    const href = news && /^https?:\/\//i.test(a.values.url || '') ? a.values.url : null;
    const values = valueRows(a.values, r);
    if (back) back.from = document.activeElement;
    if (S.fresh.has(id)) { markSeen([id]); paint(); }
    openDrawer('alert', { id, back, hadRule: !!r }, 'Alert').append(...[
      back ? link('← Back to the rule', () => backTo(back), { class: 'link td-start' }) : null,
      el('div', { class: 'td-line' }, el('span', { class: 'ticker' }, a.symbol), r ? badge(r) : null),
      el('h2', { class: 'page-title td-clamp' }, news ? 'New press release' : r ? r.name || `${a.symbol} ${condText(r.condition)}` : ruleTitle(a.rule_id)),
      news ? el('p', { class: 'td-news' }, href ? el('a', { href, target: '_blank', rel: 'noopener noreferrer' }, a.values.title) : a.values.title) : null,
      r && !r.name && !news && (r.condition.all || r.condition.any)?.some((x) => x.all || x.any) ? tree(r.condition) : null,
      r ? (r.name || news) && el('p', {}, `${a.symbol} ${condText(r.condition)}`) : el('p', { class: 'td-dim' }, 'The rule was deleted, so its condition is no longer known. Its alerts stay.'),
      values.length ? el('h3', { class: 'cell-title' }, 'Values when it fired') : null,
      values.length ? pairs(values.map(([k, v]) => [k, v, v !== 'no value'])) : null,
      el('h3', { class: 'cell-title' }, 'Time'),
      pairs([[news ? 'Published' : isDaily(a) ? 'Daily candle' : 'Triggered', isDaily(a) ? day(a.triggered_at.slice(0, 10)) : full(a.triggered_at)], ['Detected', full(a.detected_at)], ...(lag(a) ? [['Delay', lag(a)]] : [])]),
      r && !back ? btn('Open rule', () => openRule(r.rule_id), 'btn-outline td-start') : null].filter(Boolean));
  }

  // ---------- a rule ----------
  const EVAL = (x) => x.startsWith('EVAL:');
  // Why a backtest would say nothing about this rule; empty when it can be tested.
  function whyNoTest(r) {
    const ops = operands(r.condition).filter((o) => !('value' in o) && !('news' in o));
    if (operands(r.condition).some(intraday)) return 'This rule uses an intraday indicator. A backtest runs on daily candles only, so it cannot test this rule.';
    if (needsNews(r.condition)) return 'This rule needs news to fire, and a backtest has no past news.';
    if (r.symbols.every(EVAL)) return 'EVAL: symbols have no daily candles, so there is nothing to test this rule on.';
    if (!ops.length) return 'This condition compares two fixed numbers, so it is the same on every day.';
    if (ops.every((o) => 'field' in o)) return 'A backtest tells nothing about this rule. Fundamentals have one value for the whole window, so the condition cannot change within it.';
    return '';
  }
  const canTest = (r) => !whyNoTest(r);
  function tree(c) {
    const list = c.all || c.any;
    if (!list) return el('div', { class: 'td-leaf' }, capital(condText(c)));
    return el('div', { class: 'td-group' }, el('p', { class: 'td-dim' }, c.all ? 'All of these' : 'Any of these'), ...list.map(tree));
  }
  function openRule(id) {
    const r = ruleOf(id);
    if (!r) return void say('This rule was deleted.');
    const cls = classOf(r.condition);
    const body = openDrawer('rule', { id, days: 30 }, `Rule ${titleOf(r)}`, true);
    const d = S.drawer;
    const hasNews = operands(r.condition).some((o) => 'news' in o);
    d.test = el('section', { class: 'td-sec', 'aria-live': 'polite' });
    const chips = el('div', { class: 'td-line' });
    const paintChips = (all) => chips.replaceChildren(tickers(r.symbols, all ? Infinity : 12), badge(r), r.symbols.length > 12 && !all ? link('Show all symbols', () => paintChips(true)) : '');
    paintChips(false);
    const firedBox = el('section', { class: 'td-sec' });
    d.paintFired = () => {
      const fired = S.alerts.filter((a) => a.rule_id === id), key = `${fired.length}|${d.allFired}|${today()}`;
      if (key === d.firedKey) return;
      const focus = firedBox.contains(document.activeElement) ? document.activeElement.dataset.key || 'more' : null;
      d.firedKey = key;
      firedBox.replaceChildren(el('div', { class: 'td-panel-head' }, el('h3', { class: 'cell-title' }, 'Its alerts'), fired.length ? el('span', { class: 'td-dim td-zone' }, `Times in ${zone()}`) : ''),
        fired.length ? el('ul', { class: 'td-list' }, ...fired.slice(0, d.allFired ? Infinity : 8).map((a) => el('li', {}, el('button', { type: 'button', class: 'td-row td-alert', 'data-key': a.alert_id, onclick: () => openAlert(a.alert_id, d) },
          el('span', { class: 'ticker', title: a.symbol }, a.symbol), el('span', { class: 'td-main' }, isNews(a) ? el('b', {}, a.values.title) : valueRows(a.values, r).slice(0, 2).map(valueLine)), el('time', {}, firedAt(a))))))
          : el('p', { class: 'td-dim' }, 'Not fired yet.'),
        fired.length > 8 && !d.allFired ? link(`Show ${fired.length - 8} earlier`, () => { d.allFired = true; d.paintFired(); }) : '');
      if (focus === 'more') firedBox.querySelectorAll('.td-alert')[8]?.focus({ preventScroll: true });
      else if (focus) firedBox.querySelector(`[data-key="${CSS.escape(focus)}"]`)?.focus({ preventScroll: true });
    };
    d.paintFired();
    body.append(
      chips, el('h2', { class: 'page-title' }, rowTitle(r)),
      tree(r.condition),
      el('p', { class: 'td-dim' }, hasNews ? `Fires once for each new press release${needsNews(r.condition) && !r.condition.news ? ' while the rest of the condition holds' : r.condition.news ? '' : ', and when the rest of the condition becomes true'}.` : `${capital(pace(cls))}. It can fire again only after the condition has been false.`),
      d.test, firedBox,
      el('div', { class: 'td-sec' }, btn('Delete rule', () => askDelete(id), 'btn-outline', { 'data-tone': 'danger' })));
    paintTest('idle');
  }
  function paintTest(state, data, d = S.drawer) {
    const r = ruleOf(d?.id);
    if (d?.kind !== 'rule' || !r) return;
    const head = (...x) => el('div', { class: 'td-panel-head' }, el('h3', { class: 'cell-title' }, 'Backtest'), ...x);
    const put = (...x) => {
      const had = d.test.contains(document.activeElement);
      d.test.replaceChildren(...x.filter(Boolean));
      if (had) (d.test.querySelector('[aria-checked=true]') || d.test.querySelector('button'))?.focus({ preventScroll: true });
    };
    const why = whyNoTest(r);
    if (why) return put(head(), note(null, why));
    const pick = el('div', { class: 'seg td-seg', role: 'radiogroup', 'aria-label': 'Window in trading days' }, ...[30, 90, 365].map((n) => el('button', { type: 'button', role: 'radio', 'aria-checked': String(n === d.days), onclick: () => { d.days = n; if (state === 'idle') paintTest('idle'); else runBacktest(); } }, `${n} days`)));
    if (state === 'idle') return put(head(pick), el('p', { class: 'td-dim' }, `See when this rule would have fired over the last ${d.days} trading days.`), btn('Backtest', runBacktest, 'btn-primary td-start'));
    if (state === 'running') return put(head(pick), el('div', { 'aria-busy': 'true' }, el('p', { class: 'td-dim' }, `Checking the last ${d.days} trading days…`), ...[80, 95, 70].map((w) => el('div', { class: 'td-bone', style: `width:${w}%` }))));
    if (state === 'failed') return put(head(pick), note('warning', el('p', { class: 'td-strong' }, 'The backtest did not run'), el('p', {}, data.status === 503 ? 'Market data is unavailable right now, so there is no result.' : data.status ? data.message : 'The engine did not answer, so there is no result.'), btn('Try again', runBacktest, 'btn-outline btn-sm')));
    const ops = operands(r.condition).filter((o) => !('value' in o));
    const tested = r.symbols.filter((x) => !EVAL(x));
    const remarks = [
      ops.every((o) => 'price' in o) && 'Counted on daily closes. Live, this rule is checked on every tick, so it can fire more often.',
      ops.some((o) => 'field' in o) && 'Today’s value of each fundamental was used for every day.',
      ops.some((o) => 'news' in o) && 'News was not counted: a backtest has no past news.',
      tested.length < r.symbols.length && 'EVAL: symbols have no daily candles and were not tested.',
    ].filter(Boolean).map((t) => el('p', {}, t));
    const list = [...data].reverse();
    const counts = tested.map((s) => [s, list.filter((a) => a.symbol === s).length]);
    if (list.length && counts.some(([, n]) => !n)) remarks.push(el('p', {}, 'A symbol with 0 alerts may also be unknown to Twelve Data.'));
    if (!list.length) {
      return put(head(pick), el('p', { class: 'cell-title' }, `Would not have fired in ${d.days} trading days`), el('p', {}, 'Either the condition never became true, or it was already true before the window began and stayed true, or a symbol is unknown to Twelve Data.'), ...remarks);
    }
    put(head(pick), el('div', { class: 'td-result' }, el('p', { class: 'stat' }, String(list.length)), el('p', { class: 'td-dim' }, `${list.length === 1 ? 'alert' : 'alerts'} in ${d.days} trading days`, counts.length > 1 ? el('br') : null, counts.length > 1 ? counts.map(([s, n]) => `${s} ${n}`).join(', ') : null)),
      ...remarks,
      el('div', { class: 'td-table' }, el('table', {}, el('thead', {}, el('tr', {}, el('th', {}, 'Date'), el('th', {}, 'Symbol'), el('th', {}, 'Values'))),
        el('tbody', {}, ...list.slice(0, d.all ? Infinity : 8).map((a) => el('tr', { tabindex: '-1' }, el('td', {}, day(a.triggered_at)), el('td', {}, el('span', { class: 'ticker' }, a.symbol)), el('td', {}, ...valueRows(a.values).map(([k, v]) => el('span', { class: 'td-val' }, `${k} `, el('span', { class: 'num' }, v))))))))),
      list.length > 8 && !d.all ? link(`Show all ${list.length}`, () => { d.all = true; paintTest('done', data); d.test.querySelectorAll('tbody tr')[8]?.focus({ preventScroll: true }); }) : null);
  }
  async function runBacktest() {
    const d = S.drawer;
    if (d?.kind !== 'rule') return;
    const run = (d.run = {}); d.all = false;
    paintTest('running');
    d.test.scrollIntoView({ block: 'nearest' });
    let state = 'done', data;
    try { data = await api.backtest(S.user, d.id, d.days); } catch (e) { state = 'failed'; data = e; }
    if (d.run !== run || (S.drawer !== d && S.drawer?.back !== d)) return;
    if (state === 'failed' && data.status === 404) { S.gone.add(d.id); takeRules(S.rules); repaint(); return S.drawer === d ? ruleGone() : undefined; }
    paintTest(state, data, d);
    d.test.querySelector('tbody tr')?.scrollIntoView({ block: 'nearest' });
  }

  // ---------- delete ----------
  function askDelete(id) {
    const r = ruleOf(id);
    if (!r) return;
    const msg = el('div', {});
    const from = document.activeElement;
    const yes = btn('Delete rule', remove, 'btn-danger');
    const keep = btn('Keep it', () => box.cancel());
    const box = el('div', { class: 'td-ask' }, el('section', { class: 'td-dialog', role: 'alertdialog', 'aria-modal': 'true', 'aria-label': 'Delete rule' },
      el('h2', { class: 'page-title' }, `Delete “${titleOf(r)}”?`), el('p', {}, 'It stops firing. Its past alerts stay. This cannot be undone.'), msg,
      el('div', { class: 'td-actions' }, keep, yes)));
    box.cancel = () => { if (yes.disabled) return; box.remove(); (from?.isConnected ? from : S.drawer?.box)?.focus(); };
    box.settle = () => { if (box.unsure && !yes.disabled && ruleOf(id)) { box.unsure = false; msg.replaceChildren(note('warning', 'The rule was not deleted and is still watching.')); } };
    layer.append(box); layer.hidden = false;
    keep.focus(); // the safe answer
    async function remove() {
      yes.disabled = true; keep.disabled = true; yes.textContent = 'Deleting…'; msg.replaceChildren();
      try { await api.deleteRule(S.user, id); } catch (e) {
        if (e.status !== 404) { // no answer does not mean "not deleted": read the rules before saying anything
          let rules = null;
          try { rules = await api.listRules(S.user); } catch { /* still unknown */ }
          if (!rules || rules.some((x) => x.rule_id === id)) {
            yes.disabled = false; keep.disabled = false; yes.textContent = 'Try again'; yes.focus(); box.unsure = !rules; beat = 0;
            msg.replaceChildren(note('warning', rules ? 'The rule was not deleted and is still watching.' : 'The engine does not answer, so it is not known yet whether the rule was deleted.'));
            return;
          }
        }
      }
      S.gone.add(id); edits += 1; beat = 0; takeRules(S.rules);
      box.remove(); if (S.drawer?.id === id) closeDrawer(); paint(); byKey('new-rule')?.focus(); say('Rule deleted. Its alerts stay.');
    }
  }

  // ---------- the rule form ----------
  const blankRow = () => ({ left: { kind: 'price' }, op: 'crosses_above', right: { kind: 'value', value: '' } });
  const blankIndicator = (name = 'rsi', interval = '5min') => ({ kind: 'indicator', name, interval, params: { ...INDICATORS[name].params }, output: INDICATORS[name].lines?.[0][0] });
  function toSide(o) {
    if ('price' in o) return { kind: 'price' };
    if ('value' in o) return { kind: 'value', value: num(o.value) };
    if ('field' in o) return { kind: 'field', field: o.field, custom: !FIELDS.some(([p]) => p === o.field) };
    const { name, interval, output, ...params } = o.indicator;
    return { ...blankIndicator(name, interval), params: { ...INDICATORS[name].params, ...params }, ...(output ? { output } : {}) };
  }
  function fromSide(s) {
    if (s.kind === 'price') return { price: {} };
    if (s.kind === 'value') return { value: toNumber(s.value) };
    if (s.kind === 'field') return { field: s.field.trim() };
    const ind = { name: s.name, interval: s.interval };
    for (const [k, v] of Object.entries(s.params)) ind[k] = toNumber(v);
    if (INDICATORS[s.name].lines) ind.output = s.output;
    return { indicator: ind };
  }
  const grouped = (t) => /^-?\d{1,3}(,\d{3})+(\.\d+)?$/.test(t) && (t.includes('.') || t.split(',').length > 2); // 90,000.5 and 1,000,000; 1,085 may mean 1.085
  const toNumber = (v) => { let t = String(v).trim(); if (grouped(t)) t = t.replaceAll(',', ''); t = t.replace(/(\d)[\s_](?=\d{3}(\D|$))/g, '$1'); return t === '' || /\s/.test(t) ? NaN : Number(t); }; // "90 000" is a number, "1 4" is not
  const badNumber = (v) => !Number.isFinite(toNumber(v));
  const fixed = (x) => x.kind === 'value' || x.kind === 'field'; // the same on every candle the engine compares
  function openForm(rule, { example = false } = {}) {
    const c = rule?.condition;
    const kept = !rule && S.draft;
    const F = kept || { symbols: rule ? [...rule.symbols] : [], name: rule?.name || '', join: c?.any ? 'any' : 'all', rows: c ? (c.all || c.any || [c]).map((x) => ({ left: toSide(x.left), op: x.op, right: toSide(x.right) })) : [blankRow()], errors: {}, tried: false, sending: false, failed: '', unknown: null, oddAt: 0 };
    if (!rule) S.draft = null;
    const body = openDrawer('form', { F }, 'New rule', true);
    const left = el('form', { class: 'td-form', id: 'td-form', novalidate: true, onsubmit: (e) => { e.preventDefault(); submit(); } });
    const reads = el('div', { class: 'td-reads-text', 'aria-live': 'polite' });
    // One button for the whole life of the form: a repaint must not take it from under the pointer.
    const create = el('button', { type: 'submit', form: 'td-form', class: 'btn btn-primary' }, 'Create rule');
    const right = el('aside', { class: 'td-reads' }, reads, el('div', { class: 'td-actions' }, create));
    body.classList.add('td-form-grid');
    body.append(left, right);
    const content = () => JSON.stringify([F.symbols, F.join, F.rows]);
    if (example) F.example = content();
    F.dirty = () => !F.done && F.example !== content() && (F.symbols.length > 0 || F.name.trim() !== '' || JSON.stringify(F.rows) !== JSON.stringify([blankRow()]));

    const build = () => {
      const rows = F.rows.map((r) => ({ left: fromSide(r.left), op: r.op, right: fromSide(r.right) }));
      return { ...(F.name.trim() ? { name: F.name.trim() } : {}), symbols: F.symbols, condition: rows.length === 1 ? rows[0] : { [F.join]: rows } };
    };
    function check() {
      const e = {};
      if (!F.symbols.length) e.symbols = 'Add at least one symbol';
      else if (F.symbols.some(EVAL) && sides().some((x) => x.kind === 'field' || x.interval === '1day')) e.symbols = 'EVAL: symbols have no daily candles, so they cannot be in a daily rule';
      F.rows.forEach((r, i) => {
        for (const side of ['left', 'right']) {
          const s = r[side];
          if (s.kind === 'value' && badNumber(s.value)) e[`${i}.${side}`] = /^\s*-?\d{1,3},\d{3}\s*$/.test(s.value) ? `Write it without the comma: ${s.value.trim().replace(',', '')} or ${s.value.trim().replace(',', '.')}` : /,/.test(s.value) ? 'Enter a number, with a point for decimals' : 'Enter a number';
          if (s.kind === 'field' && !/^[A-Za-z0-9_-]+(\.[A-Za-z0-9_-]+)+$/.test(s.field.trim())) e[`${i}.${side}`] = 'Enter the endpoint, then the path, separated by dots';
          if (s.kind === 'indicator') for (const [k, v] of Object.entries(s.params)) if (badNumber(v) || toNumber(v) <= 0) e[`${i}.${side}.${k}`] = `${PARAM_TEXT[k] || k}: enter a number above zero`;
        }
      });
      return e;
    }
    const select = (options, value, on, label, at, cls = '') => {
      const x = el('select', { class: `input ${cls}`, 'aria-label': label, 'data-f': `${at}.${label}`, onchange: (e) => on(e.target.value) }, ...options.map(([v, t]) => el('option', { value: v }, t)));
      x.value = value;
      return x;
    };
    const errId = (key) => `td-err-${key.replaceAll('.', '-')}`;
    const edited = (key) => {
      if (key && F.errors[key]) { // the reason goes once the trader changes what it was about
        delete F.errors[key];
        left.querySelector(`#${errId(key)}`)?.remove();
        for (const n of left.querySelectorAll(`[aria-describedby="${errId(key)}"]`)) n.removeAttribute('aria-invalid');
      }
      F.failed = ''; dropName(); paintReads();
    };
    // An example's name describes the example; a changed rule does not keep it.
    function dropName() {
      if (!F.example || F.example === content()) return;
      F.example = null; F.name = '';
      const n = left.querySelector('[data-f="name.Name"]'); if (n) n.value = '';
    }
    const redraw = (to) => {
      const at = to || (left.contains(document.activeElement) ? document.activeElement.dataset.f : null);
      dropName(); paintLeft(); paintReads();
      if (at) left.querySelector(`[data-f="${CSS.escape(at)}"]`)?.focus({ preventScroll: !to });
    };
    F.redraw = () => redraw();
    const clearSide = (key) => { for (const k of Object.keys(F.errors)) if (k === 'symbols' || k === key || k.startsWith(`${key}.`)) delete F.errors[k]; };
    const err = (key) => (F.errors[key] ? el('span', { class: 'field-hint td-bad', id: errId(key) }, F.errors[key]) : null);
    const text = (value, on, label, key, props = {}) => el('input', { class: 'input', value, 'aria-label': label, 'data-f': `${key}.${label}`, 'aria-invalid': F.errors[key] ? 'true' : null, 'aria-describedby': F.errors[key] ? errId(key) : null, oninput: (e) => { on(e.target.value); edited(key); }, ...props });

    function symbolField() {
      const menu = el('div', { class: 'popover td-menu', id: 'td-menu', role: 'listbox', hidden: true });
      let found = [], active = -1;
      const clean = (t) => (/^eval:/i.test(t) ? `EVAL:${t.slice(5)}` : t.toUpperCase());
      const take = (raw) => {
        for (const part of raw.replace(/\s*\/\s*/g, '/').split(/^\s*eval:/i.test(raw) ? /[,;\n]+/ : /[,;\s]+/)) {
          const v = clean(part.trim());
          if (!v || F.symbols.includes(v)) continue;
          F.symbols.push(v);
          if (!listed(v)) F.oddAt = Infinity; // its note is not on screen yet
        }
        delete F.errors.symbols; F.failed = '';
      };
      const add = (raw) => { take(raw); redraw('symbols'); };
      const choose = () => { // Enter keeps what was typed; another instrument is taken only when it is highlighted
        const pick = active >= 0 ? found[active][0] : input.value.trim();
        input.value = ''; add(pick);
      };
      const input = el('input', {
        id: 'td-symbol', 'data-f': 'symbols', class: 'td-symbol', autocomplete: 'off', role: 'combobox', 'aria-controls': 'td-menu', 'aria-expanded': 'false', placeholder: F.symbols.length ? 'Add another' : 'EUR/USD, BTC/USD, AAPL', 'aria-invalid': F.errors.symbols ? 'true' : null,
        oninput: () => suggest(), onclick: () => suggest(),
        onblur: () => { hide(); if (document.hasFocus()) F.pending(pressed); }, // a switch of windows is not the end of typing
        onpaste: (e) => { const t = e.clipboardData.getData('text'); if (/[,;\s]/.test(t.trim())) { e.preventDefault(); add(t); } },
        onkeydown: (e) => {
          if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
            e.preventDefault();
            if (menu.hidden) suggest();
            if (found.length) { active = (active + (e.key === 'ArrowDown' ? 1 : active < 0 ? 0 : -1) + found.length) % found.length; mark(); }
          }
          if ((e.key === 'Enter' && (input.value.trim() || active >= 0)) || (e.key === ',' && input.value.trim())) { e.preventDefault(); choose(); }
          if (e.key === 'Backspace' && !e.repeat && !input.value && F.symbols.length) { F.symbols.pop(); redraw('symbols'); }
          if (e.key === 'Escape' && !menu.hidden) { e.preventDefault(); e.stopPropagation(); hide(); }
        },
      });
      // Leaving the field keeps what was typed. While a button is being pressed nothing moves: the chip and its note are drawn after the release.
      F.pending = (wait) => {
        if (!input.value.trim()) return;
        take(input.value);
        const show = () => { if (!input.isConnected) return; dropName(); left.querySelector('.td-symbols').replaceWith(symbolField()); paintReads(); };
        if (wait) afterPress.push(show); else show();
      };
      function hide() { menu.hidden = true; active = -1; input.setAttribute('aria-expanded', 'false'); }
      function mark() { [...menu.children].forEach((n, i) => { n.toggleAttribute('data-active', i === active); n.setAttribute('aria-selected', String(i === active)); }); input.setAttribute('aria-activedescendant', active >= 0 ? `td-opt-${active}` : ''); }
      function suggest() {
        const q = input.value.trim().toLowerCase();
        found = SYMBOLS.filter(([k, n]) => !F.symbols.includes(k) && (!q || k.toLowerCase().includes(q) || k.replace('/', '').toLowerCase().includes(q) || n.toLowerCase().includes(q))).slice(0, 6);
        active = -1;
        menu.replaceChildren(...found.map(([k, n, t], i) => el('button', { type: 'button', role: 'option', id: `td-opt-${i}`, tabindex: '-1', onmousedown: (e) => { e.preventDefault(); input.value = ''; add(k); } }, el('span', { class: 'ticker' }, k), el('span', { class: 'td-main' }, n), el('span', { class: 'td-dim' }, t))));
        menu.hidden = !found.length; input.setAttribute('aria-expanded', String(!menu.hidden));
      }
      const odd = F.symbols.filter((s) => !listed(s));
      if (F.oddAt === Infinity) F.oddAt = Date.now();
      const meant = odd.map((s) => [s, SYMBOLS.find(([k, n]) => !F.symbols.includes(k) && (n.split(' ')[0].toUpperCase() === s || k.replace('/', '') === s))?.[0]]).filter(([, k]) => k);
      return el('div', { class: 'field td-symbols' }, el('label', { for: 'td-symbol' }, 'Symbols'),
        el('div', { class: 'td-pop' }, el('div', { class: 'input input-group input-chips', 'data-bad': !!F.errors.symbols },
          ...F.symbols.map((s) => el('span', { class: 'ticker td-chip', title: s }, el('span', {}, s), el('button', { type: 'button', 'aria-label': `Remove ${s}`, onclick: () => { F.symbols = F.symbols.filter((x) => x !== s); redraw('symbols'); } }, '×'))), input), menu),
        err('symbols'),
        odd.length ? note('warning', el('p', {}, `${odd.join(', ')} ${odd.length > 1 ? 'are' : 'is'} not in our short list and ${odd.length > 1 ? 'were' : 'was'} not checked. A misspelt symbol never fires.`),
          ...meant.map(([s, k]) => link(`Use ${k} instead of ${s}`, () => { F.symbols = F.symbols.map((x) => (x === s ? k : x)); redraw('symbols'); }))) : null);
    }

    const sides = () => F.rows.flatMap((r) => [r.left, r.right]);
    function usualInterval(row, side) {
      const others = F.rows.flatMap((r) => ['left', 'right'].filter((k) => r !== row || k !== side).map((k) => r[k]));
      return others.some((x) => x.kind === 'field') ? '1day' : others.findLast((x) => x.kind === 'indicator')?.interval || '5min';
    }
    function sideField(r, i, side) {
      const s = r[side], key = `${i}.${side}`, isLeft = side === 'left';
      const kinds = [...(isLeft ? [] : [['value', 'Number']]), ...(isLeft || r.left.kind !== 'price' ? [['price', 'Price']] : []), ['indicator', 'Indicator'], ['field', 'Fundamental']];
      // A new indicator follows the rest of the rule, so a daily rule does not start out mixed.
      const change = (kind) => {
        r[side] = kind === 'indicator' ? blankIndicator(isLeft ? 'rsi' : 'sma', usualInterval(r, side)) : kind === 'field' ? { kind, field: FIELDS[0][0] } : kind === 'value' ? { kind, value: '' } : { kind };
        if (isLeft && kind === 'price' && r.right.kind === 'price') r.right = { kind: 'value', value: '' };
        if (fixed(r.left) && fixed(r.right)) r.op = { crosses_above: 'gt', crosses_below: 'lt' }[r.op] || r.op;
        clearSide(key); redraw();
      };
      const parts = [select(kinds, s.kind, change, isLeft ? 'What to watch' : 'Compare with', key)];
      if (s.kind === 'value') parts.push(text(s.value, (v) => { s.value = v; }, 'Number', key, { inputmode: 'decimal', placeholder: r.left.kind === 'price' ? '1.085' : '' }));
      if (s.kind === 'indicator') {
        const spec = INDICATORS[s.name];
        parts.push(select(Object.entries(INDICATORS).map(([k, v]) => [k, v.title]), s.name, (v) => { r[side] = blankIndicator(v, s.interval); clearSide(key); redraw(); }, 'Indicator', key),
          select(INTERVALS, s.interval, (v) => { s.interval = v; clearSide(key); redraw(); }, 'Interval', key),
          ...Object.keys(spec.params).map((p) => el('label', { class: 'td-param' }, el('span', {}, PARAM_TEXT[p]), text(String(s.params[p]), (v) => { s.params[p] = v; }, PARAM_TEXT[p], `${key}.${p}`, { inputmode: 'decimal' }))),
          spec.lines ? select(spec.lines, s.output, (v) => { s.output = v; edited(); }, 'Line', key) : null);
      }
      if (s.kind === 'field') {
        parts.push(select([...FIELDS, ['', 'Other, by path…']], s.custom ? '' : s.field, (v) => { r[side] = v ? { kind: 'field', field: v } : { kind: 'field', field: '', custom: true }; clearSide(key); redraw(); }, 'Fundamental', key, 'td-grow'));
        if (s.custom) parts.push(text(s.field, (v) => { s.field = v; }, 'Path', key, { placeholder: 'income_statement.income_statement.1.sales', class: 'input td-full num' }), el('span', { class: 'field-hint td-full' }, 'A path that does not exist is not an error: the comparison is just never true.'));
      }
      if (isLeft) parts.push(select(fixed(r.left) && fixed(r.right) ? OPS.filter(([k]) => !k.startsWith('crosses')) : OPS, r.op, (v) => { r.op = v; edited(`${i}.op`); }, 'Comparison', key, 'td-op'));
      return el('div', { class: 'td-side' }, ...parts.filter(Boolean), ...[key, ...Object.keys(s.params || {}).map((p) => `${key}.${p}`)].map(err).filter(Boolean).map((e) => el('div', { class: 'td-full' }, e)));
    }
    function rowField(r, i) {
      return el('fieldset', { class: 'cell td-cond' }, el('legend', { class: 'td-sr' }, `Condition ${i + 1}`),
        sideField(r, i, 'left'), err(`${i}.op`), sideField(r, i, 'right'),
        F.rows.length > 1 ? el('button', { type: 'button', class: 'td-drop', 'aria-label': `Remove condition ${i + 1}`, onclick: () => { F.rows.splice(i, 1); F.errors = {}; redraw('add'); } }, icon('trash')) : null);
    }
    function paintLeft() {
      left.replaceChildren(
        el('div', { class: 'td-line' }, el('h2', { class: 'page-title' }, 'New rule'), kept ? link('Start over', () => { F.done = true; S.draft = null; openForm(); }) : null), symbolField(),
        el('div', { class: 'field' }, el('div', { class: 'td-line' }, F.rows.length > 1 ? 'Fires when' : 'Condition',
          F.rows.length > 1 ? el('div', { class: 'seg td-seg', role: 'radiogroup', 'aria-label': 'How the conditions combine' }, ...[['all', 'All of these'], ['any', 'Any of these']].map(([k, t]) => el('button', { type: 'button', role: 'radio', 'aria-checked': String(F.join === k), 'data-f': `join.${k}`, onclick: () => { F.join = k; redraw(); } }, t))) : null),
          el('div', { class: 'cells' }, ...F.rows.map(rowField)), el('div', {}, link('+ Add condition', () => { F.rows.push({ left: blankIndicator('rsi', usualInterval()), op: 'lt', right: { kind: 'value', value: '' } }); redraw(`${F.rows.length - 1}.left.What to watch`); }, { 'data-f': 'add' }))),
        el('label', { class: 'field' }, el('span', {}, 'Name ', el('span', { class: 'td-dim' }, 'optional')), text(F.name, (v) => { F.name = v; F.example = null; }, 'Name', 'name'), err('name')));
    }
    function remarks(rule, cls) {
      const out = [];
      const crossings = F.rows.filter((r) => r.op.startsWith('crosses')).length, daily = cls === 'daily';
      const holds = F.join === 'any' ? crossings < F.rows.length : !crossings; // it may be true from the start
      if (holds) out.push(daily ? 'If this is already true on the latest candle, it fires right after you create it.' : 'If this is already true, it fires on the next tick.');
      if (daily && crossings && !holds) out.push('If it crossed on the latest closed candle, it fires right after you create it.');
      if (crossings > 1 && F.join === 'all') out.push(`${crossings > 2 ? 'All' : 'Both'} crossings must happen on the same ${daily ? 'daily candle' : 'tick'}. For one of them “is above” or “is below” is usually what you want.`);
      if (daily) out.push(sides().some((x) => x.kind === 'price') ? 'Price means the close of the latest closed daily candle. Today’s open candle is not used.' : 'Today’s open candle is not used.');
      if (F.rows.some((r) => ['left', 'right'].some((k) => r[k].kind === 'field' && isSurprise(r[k].field)))) out.push('It does not report every release: if the next report also passes the threshold, there is no second alert.');
      return out;
    }
    function paintReads() {
      const errors = check(), ok = !Object.keys(errors).length;
      let cls = 'stream', rule = null;
      try { rule = build(); cls = classOf(rule.condition); } catch { /* a side is still being typed */ }
      const mixed = cls === 'mixed';
      const words = F.rows.map((r) => {
        const side = (s) => (s.kind === 'value' && badNumber(s.value) ? '…' : s.kind === 'field' && !s.field ? '…' : operandText(fromSide(s)).replaceAll('NaN', '…'));
        return `${side(r.left)} ${opText(r.op)} ${side(r.right)}`;
      }).join(F.join === 'all' ? ' and ' : ' or ');
      left.inert = F.sending; // what is on its way cannot be changed
      create.disabled = F.sending || mixed; create.textContent = F.sending ? 'Creating…' : 'Create rule';
      const mix = () => {
        const rows = F.rows.filter((r) => ['left', 'right'].some((k) => r[k].kind === 'indicator' && r[k].interval !== '1day'));
        const daily = F.rows.filter((r) => ['left', 'right'].some((k) => r[k].kind === 'field' || (r[k].kind === 'indicator' && r[k].interval === '1day')));
        return note('warning', el('p', { class: 'td-strong' }, 'One rule cannot hold both'), el('p', {}, 'An indicator on minutes or hours is checked on ticks; a 1 day indicator or a fundamental is checked once a day.'),
          btn('Use 1 day everywhere', () => { for (const r of rows) for (const k of ['left', 'right']) if (r[k].kind === 'indicator') r[k].interval = '1day'; redraw('add'); }, 'btn-outline btn-sm'),
          daily.length < F.rows.length ? btn(`Remove the daily condition${daily.length > 1 ? 's' : ''}`, () => { F.rows = F.rows.filter((r) => !daily.includes(r)); redraw('add'); }, 'btn-outline btn-sm') : null);
      };
      reads.replaceChildren(...[el('h3', { class: 'cell-title' }, 'Your rule'),
        el('p', { class: 'td-said' }, `${F.symbols.join(', ') || '…'} ${words}`, mixed ? '' : `, ${pace(cls)}.`),
        mixed ? mix() : null, ...(mixed ? [] : remarks(rule, cls).map((t) => el('p', {}, t))),
        F.symbols.length > 1 ? el('p', {}, 'Each symbol is watched and fires on its own.') : null,
        F.failed ? note('warning', F.failed) : null, F.tried && !ok ? el('p', { class: 'td-bad' }, 'Something in the form still needs a value.') : null].filter(Boolean));
    }
    // The engine names the place: "condition.all[1].right: missing".
    function place(message) {
      const m = /^(symbols|name|condition)(?:\.(?:all|any)\[(\d+)\])?(?:\.(left|op|right))?(?:\.indicator\.(\w+))?[^:]*:\s*(.+)$/s.exec(message);
      if (m && m[1] !== 'condition') F.errors[m[1]] = m[5];
      else if (m && F.rows[Number(m[2] || 0)]) {
        const at = `${Number(m[2] || 0)}.${m[3] || 'left'}`, known = m[4] in (F.rows[Number(m[2] || 0)][m[3] || 'left'].params || {});
        F.errors[known ? `${at}.${m[4]}` : at] = known ? `${PARAM_TEXT[m[4]] || m[4]}: ${m[5]}` : m[5];
      }
      else F.failed = `The engine refused the rule: ${message}`;
    }
    const same = (a, b) => JSON.stringify([a.symbols, a.condition]) === JSON.stringify([b.symbols, b.condition]);
    function done(id, rules) {
      if (rules) takeRules(rules);
      F.done = true; F.unknown = null; S.added = id; edits += 1; beat = 0;
      if (S.draft === F) S.draft = null;
      const mine = S.drawer?.F === F;
      S.twins = rules && F.sent ? rules.filter((r) => !F.sent.before.has(r.rule_id) && same(r, F.sent.rule)).length : 0;
      if (mine) { closeDrawer(); clearSearch(); } // the new rule is on show whatever was searched for
      paint(); if (mine) byKey(`rule-${id}`)?.focus({ preventScroll: true });
      say('Rule created. It is being watched.');
    }
    // After a request without an answer: the rule it would have made, if it is in the list by now.
    const found = (rules) => F.unknown && rules.find((r) => !F.unknown.before.has(r.rule_id) && same(r, F.unknown.rule));
    function arrived(rules = S.rules) {
      const made = !F.sending && !F.done && found(rules);
      if (!made) return false;
      if (same(F.unknown.rule, build())) { done(made.rule_id, rules); return true; }
      F.unknown = null; S.added = made.rule_id; F.failed = 'The rule you sent before was created after all and is being watched. What you see here is a changed version; creating it makes a second rule.';
      F.redraw(); return true;
    }
    F.arrived = arrived;
    const open = () => S.drawer?.F === F;
    const firstBad = () => left.querySelector('input[aria-invalid=true]')?.focus();
    async function submit() {
      if (F.sending || F.done) return;
      const gen = generation, user = S.user;
      F.pending?.(); F.tried = true; F.failed = ''; F.errors = check();
      if (Object.keys(F.errors).length) { redraw(); firstBad(); return; }
      if (create.disabled) return;
      if (Date.now() - F.oddAt < 800) { F.oddAt = 0; F.failed = 'Check the symbol first: it is not in our short list. If it is right, press Create rule again.'; redraw(); return; }
      const rule = build();
      F.sending = true; redraw();
      let rules = null;
      try {
        if (F.unknown) { // an earlier try may have gone through: look before sending anything
          rules = await api.listRules(user);
          if (gen !== generation) return;
          F.sending = false;
          if (arrived(rules)) return;
          F.sending = true;
        }
        F.unknown ||= { before: new Set((rules || S.rules).map((r) => r.rule_id)), rule };
        F.unknown.rule = rule; F.sent = F.unknown;
        const { rule_id: id } = await api.createRule(user, rule);
        try { rules = await api.listRules(user); } catch { rules = [...S.rules, { rule_id: id, name: rule.name || '', symbols: rule.symbols, condition: rule.condition }]; }
        if (gen !== generation) return;
        F.sending = false;
        return done(id, rules);
      } catch (e) {
        if (gen !== generation) return; // another user's desk by now
        F.sending = false;
        if (e.status === 400) { F.unknown = null; place(e.message); }
        else if (e.status) { if (e.status < 500) F.unknown = null; F.failed = `The engine could not create the rule: ${e.message}. Nothing you entered is lost; try again.`; }
        else {
          try { const now = await api.listRules(user); if (gen !== generation || arrived(now)) return; F.failed = 'The engine did not answer, and the rule is not in your list yet. This page keeps checking; if it does not appear, try again.'; }
          catch { F.failed = 'The engine does not answer, so it is not known yet whether the rule was created. This page checks as soon as the engine is back.'; }
        }
        F.tried = false;
        if (open()) { F.redraw(); (layer.querySelector('input[aria-invalid=true]') || layer.querySelector('.td-reads .btn-primary'))?.focus(); }
        else { S.draft = F; say('The rule was not confirmed. Open New rule to see what you entered.'); }
      }
    }
    redraw();
    (F.symbols.length ? left.querySelector('.td-cond [data-f]') : left.querySelector('#td-symbol'))?.focus({ preventScroll: true });
    S.drawer.submit = submit;
  }

  const ready = S.user ? (S.names = saved('names') || {}, S.seen = saved('seen') || '', S.seenIds = saved('seenIds') || [], paint(), start()) : (paint(), Promise.resolve());
  return { ready, state: S, tick, openAlert, openRule, openForm, askDelete, runBacktest, submit: () => S.drawer?.submit?.(), search: (q) => { search.value = q; S.query = q.toLowerCase(); paint(); }, stop };
};

// Keeps its pace in a hidden tab, where browsers slow a page's own timers: the beat comes from a Web Worker when allowed.
function ticker(ms, beat) {
  try {
    const url = URL.createObjectURL(new Blob([`setInterval(() => postMessage(0), ${Number(ms)})`], { type: 'text/javascript' }));
    const w = new Worker(url);
    let fallback = null;
    w.onmessage = beat;
    w.onerror = () => { fallback ||= setInterval(beat, ms); };
    return () => { w.terminate(); clearInterval(fallback); URL.revokeObjectURL(url); };
  } catch { const t = setInterval(beat, ms); return () => clearInterval(t); }
}
function memoryStore() { const m = new Map(); return { get: (k) => m.get(k), set: (k, v) => m.set(k, v) }; }
window.browserStore = () => ({
  get(k) { try { return JSON.parse(localStorage.getItem(`td-alerts:${k}`)); } catch { return null; } },
  set(k, v) { try { localStorage.setItem(`td-alerts:${k}`, JSON.stringify(v)); } catch { /* private mode: the desk works, it just forgets */ } },
});
window.httpApi = (base = '') => {
  async function call(method, path, body, ms = 10_000) {
    let res;
    try { res = await fetch(base + path, { method, signal: AbortSignal.timeout(ms), ...(body ? { headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) } : {}) }); } catch { throw Object.assign(new Error('no answer'), { status: 0 }); }
    if (res.status === 204) return null;
    const json = await res.json().catch(() => null);
    if (!res.ok || !json) throw Object.assign(new Error(json?.error || `HTTP ${res.status}`), { status: res.ok || (res.status >= 500 && !json?.error) ? 0 : res.status }); // a proxy's 502 or 504 is not the engine's answer
    return json;
  }
  const u = (id) => `/users/${encodeURIComponent(id)}`;
  return {
    listRules: async (id) => (await call('GET', `${u(id)}/rules`)).rules,
    createRule: (id, rule) => call('POST', `${u(id)}/rules`, rule),
    deleteRule: (id, rule) => call('DELETE', `${u(id)}/rules/${encodeURIComponent(rule)}`),
    backtest: async (id, rule, days) => (await call('GET', `${u(id)}/rules/${encodeURIComponent(rule)}/backtest?days=${days}`, null, 60_000)).alerts,
    listAlerts: async (id, since) => (await call('GET', `${u(id)}/alerts${since ? `?since=${encodeURIComponent(since)}` : ''}`)).alerts,
    // '' when prices arrive, otherwise what is wrong
    ready: async () => { try { await call('GET', '/readyz'); return ''; } catch (e) { if (e.status === 503) return e.message; throw e; } },
  };
};
