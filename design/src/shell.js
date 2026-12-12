// The rig's shell: loads screens/<id>.html (and its layout) on demand, animates between screens,
// wires data-go / data-open / data-close / data-toast, shows the screen's references,
// and keeps comments pinned to elements (shared through the artifact's db).
(() => {
  const $ = (s, r = document) => r.querySelector(s);
  const h = (tag, props = {}, ...kids) => {
    const n = Object.assign(document.createElement(tag), props);
    n.append(...kids.filter((k) => k != null));
    return n;
  };
  const cache = new Map();
  const getText = (url) => {
    if (!cache.has(url)) {
      const p = fetch(url).then((r) => (r.ok ? r.text() : Promise.reject(new Error(`${url}: ${r.status}`))));
      p.catch(() => cache.delete(url));
      cache.set(url, p);
    }
    return cache.get(url);
  };
  const pause = (ms) => new Promise((done) => setTimeout(done, ms));
  const local = {
    get(k) { try { return localStorage.getItem(k); } catch { return null; } },
    set(k, v) { try { localStorage.setItem(k, v); } catch { /* storage is optional */ } },
  };

  const el = {
    root: document.documentElement, body: $('#rig-body'), frame: $('#frame'), scroll: $('#frame-scroll'),
    host: $('#overlay-host'), pins: $('#pins'), toasts: $('#toasts'), bar: $('#rig-bar'), unfold: $('#rig-unfold'),
    select: $('#rig-screen'), pick: $('#rig-pick'), commentsBtn: $('#rig-comments'), commentsCount: $('#rig-comments-count'),
    refsBtn: $('#rig-refs'), planBtn: $('#rig-plan'),
    variants: $('#rig-variants'), vname: $('#rig-vname'), choice: $('#rig-choice'),
    sideMeta: $('#side-meta'), sideBody: $('#side-body'), tabs: [...document.querySelectorAll('.side-tabs button')],
    box: $('#pick-box'), composer: $('#composer'), composerLabel: $('#composer-label'), composerText: $('#composer-text'),
    lightbox: $('#lightbox'),
  };
  let manifest = { screens: [] };
  let current = null;      // screen entry now shown
  let variant = null;      // its variant now shown (null when the screen has none)
  let curFile = '';
  const chosen = {};       // last variant looked at, per screen
  let layoutName = null;   // layout now mounted
  let pendingDir = null;   // direction of the next navigation
  let pendingFocus = null; // comment to show once its screen is rendered
  let refs = [];
  let bd = {};             // the screen's breakdown: goal, take, skip, tradeoffs, open, refs
  let plan = null;
  let refOpen = null;
  let side = null;         // null | 'refs' | 'comments'
  let token = 0;

  // ---------- screens ----------
  const screenById = (id) => manifest.screens.find((s) => s.id === id);

  async function runScripts(root) {
    // scripts in a fetched fragment do not run by themselves; each gets its own block scope and `rig.root`.
    // <script src="partials/x.js"> is fetched and inlined, so shared code lives in one file.
    window.rig = { root, go, open: openOverlay, toast };
    for (const old of [...root.querySelectorAll('script')]) {
      const src = old.getAttribute('src');
      let code = old.textContent;
      if (src) { try { code = await getText(src); } catch { continue; } }
      old.replaceWith(h('script', { textContent: `{${code}\n}` }));
    }
  }

  // favicon: a price line crossing its level
  (() => {
    const svg = '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 32 32"><rect width="32" height="32" rx="7" fill="#1240e0"/><path d="M5 17h22" stroke="#fff" stroke-opacity=".55" stroke-width="2" stroke-dasharray="3 3"/><path d="M6 24l7-5 4 3 9-14" fill="none" stroke="#fff" stroke-width="3" stroke-linecap="round" stroke-linejoin="round"/></svg>';
    const link = document.head.querySelector('link[rel=icon]') || document.head.appendChild(h('link', { rel: 'icon' }));
    link.href = `data:image/svg+xml,${encodeURIComponent(svg)}`;
  })();

  const variantOf = (screen, vid) => screen.variants?.find((v) => v.id === vid) || screen.variants?.[0] || null;
  const letterOf = (screen, v) => String.fromCharCode(65 + screen.variants.indexOf(v));
  const nameOf = (id, vid) => (vid && screenById(id)?.variants?.length ? `${id}--${vid}` : id);
  const curKey = () => (current ? nameOf(current.id, variant?.id) : '');
  const keyOf = (c) => (c.variant ? `${c.screen}--${c.variant}` : c.screen);

  async function render(name) {
    const parts = String(name || '').split('--');
    const [id, vid] = parts;
    const screen = screenById(id) || screenById(manifest.start) || manifest.screens[0];
    if (!screen) return;
    const v = variantOf(screen, vid || chosen[screen.id]);
    if (v) chosen[screen.id] = v.id;
    const my = ++token;
    const dir = pendingDir || 'fade';
    pendingDir = null;
    closeComposer();
    const layout = v?.layout || screen.layout || null;
    const file = v?.file || screen.file || `screens/${screen.id}.html`;
    let html;
    let layoutHtml = null;
    try {
      [html, layoutHtml] = await Promise.all([
        getText(file),
        layout && layout !== layoutName ? getText(`layouts/${layout}.html`) : null,
      ]);
    } catch (err) {
      html = `<p class="frame-note">Не удалось загрузить экран (${err.message}).</p>`;
    }
    if (my !== token) return;

    const sameLayout = current && layout === layoutName && layout;
    const vtEl = sameLayout ? $('[data-slot]', el.scroll) : el.scroll;
    const swap = async () => {
      for (const o of [...el.host.children]) { // a layout's own overlays go back home; a screen's are dropped
        if (sameLayout && o.rigHome?.isConnected && !o.rigHome.closest('[data-slot]')) { o.hidden = true; o.rigHome.append(o); } else o.remove();
      }
      delete el.host.dataset.open;
      el.pins.replaceChildren();
      if (!sameLayout) {
        el.scroll.innerHTML = layoutHtml || (layout ? '<main data-slot></main>' : '');
        layoutName = layout;
        if (layout) await runScripts(el.scroll);
      }
      const target = layout ? $('[data-slot]', el.scroll) : el.scroll;
      target.innerHTML = html;
      await runScripts(target);
      target.scrollTop = 0;
      el.scroll.scrollTop = 0;
      for (const n of el.scroll.querySelectorAll('[data-nav]')) {
        if (n.dataset.nav === (screen.nav || screen.id)) n.setAttribute('aria-current', 'page');
        else n.removeAttribute('aria-current');
      }
      await pause(50); // lets Tailwind write the classes of the new markup before the snapshot (no rAF: rendering is held here)
    };

    let done = Promise.resolve();
    if (current && document.startViewTransition) {
      el.root.dataset.nav = dir;
      vtEl.classList.add('vt');
      const vt = document.startViewTransition(swap);
      done = vt.finished.catch(() => {}).then(() => { for (const n of document.querySelectorAll('.vt')) n.classList.remove('vt'); });
      await vt.updateCallbackDone.catch(() => {});
    } else {
      await swap();
    }
    current = screen;
    variant = v;
    curFile = file;
    refOpen = null;
    el.select.value = screen.id;
    drawVariants();
    loadRefs(screen);
    updateCounts();
    renderSide();
    done.then(() => {
      if (my !== token) return;
      drawPins();
      if (pendingFocus) { const c = pendingFocus; pendingFocus = null; focusComment(c); }
    });
  }

  function go(id, dir = 'forward', vid = chosen[id]) {
    pendingDir = dir;
    const name = nameOf(id, vid);
    if (location.hash.slice(1) === name) render(name);
    else location.hash = name;
  }
  function drawVariants() {
    const list = current.variants || [];
    el.variants.hidden = list.length < 2;
    el.vname.hidden = list.length < 2 || !!variant?.note;
    el.vname.textContent = variant?.title || '';
    // what is being chosen on this screen, and what the variant on show stands for
    el.choice.hidden = !(current.choice || variant?.note);
    el.choice.replaceChildren(
      current.choice ? h('b', { textContent: `Выбираем: ${current.choice}` }) : null,
      variant?.note ? h('span', { textContent: `${letterOf(current, variant)}. ${variant.note}` }) : null);
    el.variants.replaceChildren(...list.map((v) => {
      const b = h('button', { type: 'button', textContent: letterOf(current, v), title: v.title });
      b.setAttribute('aria-pressed', String(v === variant));
      b.addEventListener('click', () => go(current.id, 'fade', v.id));
      return b;
    }));
  }
  function step(delta) {
    const i = manifest.screens.indexOf(current);
    const next = manifest.screens[(i + delta + manifest.screens.length) % manifest.screens.length];
    if (next) go(next.id, 'fade');
  }

  // ---------- overlays and toasts ----------
  function openOverlay(id) {
    const o = document.getElementById(id);
    if (!o) return;
    if (o.parentElement !== el.host) { o.rigHome = o.parentElement; el.host.append(o); }
    for (const other of el.host.children) if (other !== o) other.hidden = true;
    o.classList.remove('closing');
    o.hidden = false;
    el.host.dataset.open = '';
    (o.querySelector('[data-autofocus]') || o).focus?.({ preventScroll: true }); // never the close button: its focus ring would be the loudest thing in the dialog
    schedulePins();
  }
  function closeOverlay(o) {
    if (!o || o.hidden) return;
    o.classList.add('closing');
    delete el.host.dataset.open;
    setTimeout(() => { o.hidden = true; o.classList.remove('closing'); schedulePins(); }, 190);
  }
  const openOne = () => [...el.host.children].find((o) => !o.hidden);

  function toast(text) {
    const t = h('div', { className: 'toast', textContent: text });
    el.toasts.append(t);
    setTimeout(() => { t.classList.add('leaving'); setTimeout(() => t.remove(), 220); }, 2600);
  }

  // ---------- comments: storage ----------
  // Shared through the artifact's db (collection "comments"); outside a viewer that offers it, kept in this browser only.
  const cm = { list: [], mode: 'loading', canWrite: true, me: null, names: {}, note: '', col: null, user: null };

  async function initComments() {
    const use = window.claude?.use ? (name) => window.claude.use(name).catch(() => null) : () => Promise.resolve(null);
    const [db, user] = await Promise.all([use('db'), use('user')]);
    if (user) {
      cm.user = user;
      cm.me = await user.id();
      if ((await user.can('data.write')) === false) cm.canWrite = false;
    }
    if (!db) {
      cm.mode = 'local';
      try { cm.list = JSON.parse(local.get('rig-comments') || '[]'); } catch { cm.list = []; }
      return commentsChanged();
    }
    cm.mode = 'shared';
    cm.col = db.collection('comments');
    const slow = setTimeout(() => { cm.note = 'Комментарии пока не загрузились: хранилище не отвечает.'; commentsChanged(); }, 10000);
    cm.col.onSnapshot((snap) => {
      if (!snap.metadata.fromCache) { clearTimeout(slow); cm.note = ''; }
      cm.list = snap.docs.map((d) => ({ id: d.id, ...d.data() }));
      commentsChanged();
    }, () => {
      clearTimeout(slow);
      cm.note = 'Комментарии недоступны в этом просмотре.';
      cm.canWrite = false;
      commentsChanged();
    });
    commentsChanged();
  }

  function commentsChanged() {
    cm.list.sort((a, b) => String(a.createdAt).localeCompare(String(b.createdAt)));
    el.pick.disabled = cm.mode === 'loading' || !cm.canWrite;
    el.pick.title = cm.canWrite ? 'Клавиша C' : 'Чтобы оставлять комментарии, нужен доступ «Contributor» или выше';
    if (!cm.canWrite) setPicking(false);
    updateCounts();
    if (side === 'comments') renderSide();
    schedulePins();
    const ids = [...new Set(cm.list.map((c) => c.author).filter(Boolean))];
    if (cm.user && ids.length) {
      cm.user.profiles(ids).then((ps) => {
        let changed = false;
        for (const id of ids) {
          const name = ps[id]?.name || '';
          if (cm.names[id] !== name) { cm.names[id] = name; changed = true; }
        }
        if (changed && side === 'comments') renderSide();
      });
    }
  }
  const saveLocal = () => local.set('rig-comments', JSON.stringify(cm.list));

  async function addComment(doc) {
    try {
      if (cm.mode === 'shared') await cm.col.add(doc);
      else { cm.list.push({ id: `l${Date.now()}`, ...doc }); saveLocal(); commentsChanged(); }
      return true;
    } catch (err) {
      if (err?.code === 'invalid_argument') { cm.canWrite = false; commentsChanged(); }
      toast(err?.code === 'quota_exceeded' ? 'Хранилище комментариев заполнено' : 'Не удалось сохранить комментарий');
      return false;
    }
  }
  async function patchComment(c, patch) {
    try {
      if (cm.mode === 'shared') await cm.col.doc(c.id).update(patch);
      else { Object.assign(cm.list.find((x) => x.id === c.id) || {}, patch); saveLocal(); commentsChanged(); }
    } catch { toast('Не удалось изменить комментарий'); }
  }
  async function removeComment(c) {
    try {
      if (cm.mode === 'shared') await cm.col.doc(c.id).delete();
      else { cm.list = cm.list.filter((x) => x.id !== c.id); saveLocal(); commentsChanged(); }
    } catch { toast('Не удалось удалить комментарий'); }
  }

  const onScreen = (key) => cm.list.filter((c) => keyOf(c) === key);
  const numberOf = (c) => onScreen(keyOf(c)).indexOf(c) + 1;
  const authorOf = (c) => (c.author && c.author === cm.me ? 'Вы' : cm.names[c.author] || (c.author ? 'Участник' : 'Вы'));
  const timeOf = (c) => {
    const d = new Date(c.createdAt);
    return Number.isNaN(+d) ? '' : d.toLocaleString('ru-RU', { day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit' });
  };

  // ---------- comments: picking an element ----------
  // An element is remembered as a path from the nearest ancestor with an id (or from the frame).
  function pathOf(node) {
    const parts = [];
    for (let n = node; n && n !== el.frame; n = n.parentElement) {
      if (n.id && /^[A-Za-z][\w-]*$/.test(n.id)) { parts.unshift(`#${n.id}`); return parts.join(' > '); }
      const same = [...n.parentElement.children].filter((s) => s.tagName === n.tagName);
      parts.unshift(n.tagName.toLowerCase() + (same.length > 1 ? `:nth-of-type(${same.indexOf(n) + 1})` : ''));
    }
    return `:scope > ${parts.join(' > ')}`;
  }
  function find(c) {
    try { return el.frame.querySelector(c.selector); } catch { return null; }
  }
  const labelOf = (node) => (node.getAttribute('aria-label') || node.innerText || node.placeholder || node.value || node.tagName.toLowerCase())
    .trim().replace(/\s+/g, ' ').slice(0, 90);
  const pickable = (t) => t instanceof Element && t !== el.host && (el.scroll.contains(t) || el.host.contains(t)) && t !== el.scroll;

  let picking = false;
  let picked = null;
  function setPicking(on) {
    picking = on && cm.canWrite && cm.mode !== 'loading';
    if (picking) document.body.dataset.picking = ''; else delete document.body.dataset.picking;
    el.pick.setAttribute('aria-pressed', String(picking));
    if (!picking) { closeComposer(); el.box.hidden = true; }
  }
  function boxAt(node, flash = false) {
    const r = node.getBoundingClientRect();
    Object.assign(el.box.style, { top: `${r.top}px`, left: `${r.left}px`, width: `${r.width}px`, height: `${r.height}px` });
    el.box.classList.remove('flash');
    el.box.hidden = false;
    if (flash) { void el.box.offsetWidth; el.box.classList.add('flash'); setTimeout(() => { if (!picking) el.box.hidden = true; }, 1400); }
  }
  function openComposer(node) {
    picked = node;
    boxAt(node);
    el.composerLabel.textContent = `Элемент: ${labelOf(node)}`;
    el.composerText.value = '';
    el.composer.hidden = false;
    const r = node.getBoundingClientRect();
    const w = el.composer.offsetWidth;
    const hgt = el.composer.offsetHeight;
    const left = Math.max(12, Math.min(r.left, innerWidth - w - 12));
    const below = r.bottom + 8 + hgt < innerHeight;
    const top = below ? r.bottom + 8 : Math.max(12, r.top - hgt - 8);
    Object.assign(el.composer.style, { left: `${left}px`, top: `${top}px` });
    el.composerText.focus();
  }
  function closeComposer() {
    picked = null;
    el.composer.hidden = true;
  }
  async function saveComposer() {
    const text = el.composerText.value.trim();
    if (!picked || !text) return el.composerText.focus();
    const doc = { screen: current.id, variant: variant?.id || null, selector: pathOf(picked), label: labelOf(picked), text, author: cm.me, createdAt: new Date().toISOString(), status: 'open' };
    closeComposer();
    el.box.hidden = true;
    if (await addComment(doc)) toast('Комментарий сохранён');
  }

  // ---------- comments: pins on the mockup ----------
  let pinsQueued = false;
  function schedulePins() {
    if (pinsQueued) return;
    pinsQueued = true;
    requestAnimationFrame(() => { pinsQueued = false; drawPins(); });
  }
  function drawPins() {
    if (!current) return;
    const base = el.frame.getBoundingClientRect();
    const have = new Map([...el.pins.children].map((p) => [p.dataset.id, p]));
    for (const c of onScreen(curKey())) {
      const node = c.status === 'done' ? null : find(c);
      const r = node && node.getClientRects().length ? node.getBoundingClientRect() : null;
      if (!r || r.bottom < base.top || r.top > base.bottom) continue;
      let pin = have.get(c.id);
      if (pin) have.delete(c.id);
      else {
        pin = h('button', { className: 'pin', type: 'button' });
        pin.dataset.id = c.id;
        pin.addEventListener('click', () => { setSide('comments'); flashCard(c.id); });
        el.pins.append(pin);
      }
      pin.textContent = numberOf(c);
      pin.ariaLabel = `Комментарий ${numberOf(c)}: ${c.text}`;
      pin.style.left = `${Math.min(r.right, base.right - 14) - base.left}px`;
      pin.style.top = `${Math.max(r.top, base.top + 14) - base.top}px`;
    }
    for (const stale of have.values()) stale.remove();
  }
  function focusComment(c) {
    if (keyOf(c) !== curKey()) { pendingFocus = c; return go(c.screen, 'fade', c.variant || undefined); }
    const node = find(c);
    if (!node || !node.getClientRects().length) return toast('Элемент сейчас не виден на экране');
    node.scrollIntoView({ block: 'center', behavior: 'smooth' });
    setTimeout(() => boxAt(node, true), 350);
  }
  function flashCard(id) {
    const card = el.sideBody.querySelector(`[data-id="${CSS.escape(id)}"]`);
    if (!card) return;
    card.scrollIntoView({ block: 'nearest', behavior: 'smooth' });
    card.classList.add('flash');
    setTimeout(() => card.classList.remove('flash'), 1400);
  }

  // ---------- side panel ----------
  async function loadRefs(screen) {
    refs = [];
    bd = {};
    try { bd = JSON.parse(await getText(`breakdown/${screen.id}.json`)); refs = bd.refs || []; } catch { /* a screen may have none */ }
    if (screen !== current) return;
    updateCounts();
    if (side === 'refs') renderSide();
  }
  function updateCounts() {
    el.commentsCount.textContent = current ? onScreen(curKey()).filter((c) => c.status !== 'done').length : 0;
  }
  function setSide(next) {
    side = next;
    if (side) el.body.dataset.side = side; else delete el.body.dataset.side;
    el.refsBtn.setAttribute('aria-pressed', String(side === 'refs'));
    el.commentsBtn.setAttribute('aria-pressed', String(side === 'comments'));
    el.planBtn.setAttribute('aria-pressed', String(side === 'plan'));
    renderSide();
    setTimeout(schedulePins, 320);
  }
  function renderSide() {
    if (!side || !current) return;
    for (const t of el.tabs) t.setAttribute('aria-selected', String(t.dataset.tab === side));
    el.sideMeta.textContent = `${current.title}${variant ? `, вариант ${letterOf(current, variant)}` : ''} · ${curFile} · ${Math.round(el.frame.clientWidth)} px`;
    el.sideBody.replaceChildren(...(side === 'plan' ? planList() : side === 'refs' ? (refOpen ? refDetail(refOpen) : breakdown()) : commentList()));
  }

  const bullets = (title, items, cls = '') => (items?.length
    ? [h('div', { className: 'side-group', textContent: title }), h('ul', { className: `bd-list ${cls}` }, ...items.map((t) => h('li', { textContent: t })))]
    : []);
  function breakdown() {
    if (!bd.goal && !refs.length && !(current.variants || []).length) return [h('p', { className: 'side-note', textContent: `Для этого экрана брейкдаун не записан. Его место: breakdown/${current.id}.json.` })];
    const out = [];
    if (bd.goal) out.push(h('p', { className: 'bd-goal', textContent: bd.goal }));
    if (bd.decision) out.push(h('p', { className: 'bd-decision', textContent: bd.decision }));
    if (bd.cases) out.push(h('p', { className: 'side-meta bd-cases', textContent: `Сценарии MVP: ${bd.cases}` }));
    out.push(...bullets('Берём', bd.take, 'take'), ...bullets('Не берём', bd.skip, 'skip'),
      ...bullets('Расширяем MVP', bd.extend, 'extend'), ...bullets('Компромиссы', bd.tradeoffs), ...bullets('Вопросы', bd.open), ...bullets('Ревью', bd.review));
    if ((current.variants || []).length > 1) {
      out.push(h('div', { className: 'side-group', textContent: 'Варианты' }));
      if (current.choice) out.push(h('p', { className: 'side-note', textContent: `Выбираем: ${current.choice}` }));
      out.push(...current.variants.map((v) => {
        const row = h('button', { className: 'plan-item', type: 'button' }, h('span', { className: 'cm-num', textContent: letterOf(current, v) }),
          h('span', {}, h('span', { className: 'ref-title', textContent: v.title }), v.note ? h('span', { className: 'plan-note', textContent: v.note }) : null));
        if (v === variant) row.dataset.current = '';
        row.addEventListener('click', () => go(current.id, 'fade', v.id));
        return row;
      }));
    }
    if (refs.length) out.push(h('div', { className: 'side-group', textContent: 'Референсы' }));
    out.push(...refs.map((r) => {
      const b = h('button', { className: 'ref-item', type: 'button' },
        ...(r.image ? [h('img', { src: r.image, alt: '', loading: 'lazy' })] : []), // a reference from the web may come without a picture
        h('span', {}, h('span', { className: 'ref-title', textContent: r.title }), h('span', { className: 'ref-source', textContent: r.source })));
      b.addEventListener('click', () => { refOpen = r; renderSide(); el.sideBody.scrollTop = 0; });
      return b;
    }));
    return out;
  }
  function refDetail(r) {
    const back = h('button', { className: 'ref-back', type: 'button', textContent: '← Брейкдаун' });
    back.addEventListener('click', () => { refOpen = null; renderSide(); });
    const shot = h('button', { className: 'ref-shot', type: 'button', ariaLabel: 'Открыть картинку на весь экран' },
      h('img', { src: r.image, alt: `${r.title}, скриншот референса` }), h('span', { textContent: 'На весь экран' }));
    shot.addEventListener('click', () => openLightbox(r.image, r.title));
    return [h('div', { className: 'ref-detail' }, back, h('h3', { textContent: r.title }), ...(r.image ? [shot] : []),
      ...bullets('Берём', r.take, 'take'), ...bullets('Не берём', r.skip, 'skip'),
      r.url ? h('a', { className: 'ref-link', href: r.url, target: '_blank', rel: 'noopener', textContent: `Открыть в ${r.source}` }) : null)];
  }

  function planList() {
    if (!plan) return [h('p', { className: 'side-note', textContent: 'План не загружен (plan.json).' })];
    const all = plan.groups.filter((g) => !g.later).flatMap((g) => g.items);
    const done = all.filter((i) => i.status === 'согласован').length;
    const out = [h('p', { className: 'bd-goal', textContent: `Согласовано ${done} из ${all.length}` }),
      h('ol', { className: 'plan-steps' }, ...plan.process.map((t) => h('li', { textContent: t })))];
    for (const g of plan.groups) {
      out.push(h('div', { className: 'side-group', textContent: g.title }));
      for (const i of g.items) {
        const built = screenById(i.id);
        const row = h(built ? 'button' : 'div', { className: 'plan-item' },
          h('span', { className: 'plan-dot' }),
          h('span', {}, h('span', { className: 'ref-title', textContent: i.title }),
            h('span', { className: 'ref-source', textContent: [i.status, i.cases && i.cases !== '—' ? i.cases : '', built ? '' : 'макета ещё нет'].filter(Boolean).join(' · ') }),
            i.note ? h('span', { className: 'plan-note', textContent: i.note }) : null));
        row.dataset.status = i.status;
        if (built) { row.type = 'button'; row.addEventListener('click', () => go(i.id, 'fade')); }
        if (current && i.id === current.id) row.dataset.current = '';
        out.push(row);
      }
    }
    // questions that are not about a screen: parked here until their own task comes up
    out.push(...bullets('Общие вопросы на потом', (plan.parked || []).map((q) => (q.from ? `${q.text} (всплыло: ${q.from})` : q.text))));
    return out;
  }

  function placeOf(c) {
    const sc = screenById(c.screen);
    const v = sc?.variants?.find((x) => x.id === c.variant);
    return (sc?.title || c.screen) + (v ? `, вариант ${letterOf(sc, v)}` : '');
  }
  function commentCard(c, withScreen) {
    const done = c.status === 'done';
    const toggle = h('button', { type: 'button', textContent: done ? 'Вернуть' : 'Решено' });
    toggle.addEventListener('click', (e) => { e.stopPropagation(); patchComment(c, { status: done ? 'open' : 'done' }); });
    const del = h('button', { type: 'button', textContent: 'Удалить' });
    del.addEventListener('click', (e) => {
      e.stopPropagation();
      if (del.dataset.sure) return removeComment(c);
      del.dataset.sure = '1';
      del.textContent = 'Точно удалить?';
      setTimeout(() => { delete del.dataset.sure; del.textContent = 'Удалить'; }, 3000);
    });
    const card = h('div', { className: 'cm', tabIndex: 0 },
      h('div', { className: 'cm-top' }, h('span', { className: 'cm-num', textContent: numberOf(c) }),
        h('span', { textContent: [authorOf(c), timeOf(c), withScreen ? placeOf(c) : ''].filter(Boolean).join(' · ') })),
      h('div', { className: 'cm-el', textContent: `Элемент: ${c.label || ''}` }),
      h('div', { className: 'cm-text', textContent: c.text }),
      cm.canWrite ? h('div', { className: 'cm-actions' }, toggle, del) : null);
    card.dataset.id = c.id;
    card.dataset.status = c.status || 'open';
    card.addEventListener('click', () => focusComment(c));
    return card;
  }
  function commentList() {
    const out = [];
    if (cm.mode === 'loading') return [h('p', { className: 'side-note', textContent: 'Загружаю комментарии…' })];
    if (cm.mode === 'local') out.push(h('p', { className: 'side-note', textContent: 'Общее хранилище здесь недоступно: комментарии сохраняются только в этом браузере.' }));
    if (cm.note) out.push(h('p', { className: 'side-note', textContent: cm.note }));
    const here = onScreen(curKey());
    const other = cm.list.filter((c) => keyOf(c) !== curKey());
    if (!here.length) {
      out.push(h('p', { className: 'side-note', textContent: cm.canWrite
        ? 'На этом экране комментариев пока нет. Нажмите «Комментировать» внизу и кликните по элементу макета.'
        : 'На этом экране комментариев пока нет.' }));
    }
    out.push(...here.map((c) => commentCard(c, false)));
    if (other.length) out.push(h('div', { className: 'side-group', textContent: 'Другие экраны' }), ...other.map((c) => commentCard(c, true)));
    return out;
  }
  function openLightbox(src, title) {
    const img = $('img', el.lightbox);
    img.src = src;
    img.alt = `${title}, скриншот референса`;
    el.lightbox.hidden = false;
    el.lightbox.focus();
  }

  // ---------- wiring ----------
  document.addEventListener('click', (e) => { // comment mode takes the click before the mockup does
    if (!picking || !pickable(e.target)) return;
    e.preventDefault();
    e.stopPropagation();
    openComposer(e.target);
  }, true);
  document.addEventListener('mousemove', (e) => {
    if (!picking || !el.composer.hidden) return;
    if (pickable(e.target)) boxAt(e.target); else el.box.hidden = true;
  });
  document.addEventListener('click', (e) => {
    if (e.target === el.host) return closeOverlay(openOne());
    if (e.target.closest('#lightbox')) return void (el.lightbox.hidden = true);
    const t = e.target.closest('[data-go], [data-open], [data-close], [data-toast]');
    if (t && el.frame.contains(t)) {
      if (t.tagName === 'A') e.preventDefault();
      const d = t.dataset;
      if ('close' in d) closeOverlay(t.closest('[data-overlay]'));
      if (d.open) openOverlay(d.open);
      if (d.toast) toast(d.toast);
      if (d.go) go(d.go, d.dir || 'forward');
    }
    schedulePins(); // a click may have moved things (filters, toggles)
  });
  document.addEventListener('input', schedulePins);
  document.addEventListener('submit', (e) => {
    e.preventDefault();
    if (e.target === el.composer) saveComposer();
  });
  document.addEventListener('keydown', (e) => {
    const typing = e.target.closest?.('input, textarea, select, [contenteditable]');
    const plain = !typing && !e.metaKey && !e.ctrlKey && !e.altKey;
    const key = e.key.toLowerCase();
    if (e.key === 'Escape') {
      if (!el.lightbox.hidden) el.lightbox.hidden = true;
      else if (!el.composer.hidden) { closeComposer(); el.box.hidden = true; }
      else if (picking) setPicking(false);
      else if (openOne()) closeOverlay(openOne());
    } else if (e.key === 'Enter' && (e.metaKey || e.ctrlKey) && e.target === el.composerText) {
      saveComposer();
    } else if (e.key === 'Enter' && e.target.matches?.('[data-go]:not(button):not(a), .cm')) {
      e.target.click();
    } else if (plain && (key === 'b' || key === 'и')) {
      setSide(side === 'refs' ? null : 'refs');
    } else if (plain && (key === 'c' || key === 'с')) {
      setPicking(!picking);
    } else if (plain && /^[1-9]$/.test(e.key) && current?.variants?.[e.key - 1]) {
      go(current.id, 'fade', current.variants[e.key - 1].id);
    }
  });
  window.addEventListener('hashchange', () => render(location.hash.slice(1)));
  el.frame.addEventListener('scroll', schedulePins, true);
  new ResizeObserver(() => { schedulePins(); if (side) el.sideMeta.textContent = el.sideMeta.textContent.replace(/\d+ px$/, `${Math.round(el.frame.clientWidth)} px`); }).observe(el.frame);

  el.select.addEventListener('change', () => go(el.select.value, 'fade'));
  $('#rig-prev').addEventListener('click', () => step(-1));
  $('#rig-next').addEventListener('click', () => step(1));
  el.pick.addEventListener('click', () => setPicking(!picking));
  el.refsBtn.addEventListener('click', () => setSide(side === 'refs' ? null : 'refs'));
  el.commentsBtn.addEventListener('click', () => setSide(side === 'comments' ? null : 'comments'));
  el.planBtn.addEventListener('click', () => setSide(side === 'plan' ? null : 'plan'));
  for (const t of el.tabs) t.addEventListener('click', () => setSide(t.dataset.tab));
  $('#side-close').addEventListener('click', () => setSide(null));
  $('#composer-cancel').addEventListener('click', () => { closeComposer(); el.box.hidden = true; });
  $('#rig-fold').addEventListener('click', () => { el.bar.hidden = true; el.unfold.hidden = false; setPicking(false); });
  el.unfold.addEventListener('click', () => { el.bar.hidden = false; el.unfold.hidden = true; });

  (async () => {
    try {
      manifest = JSON.parse(await getText('manifest.json'));
    } catch (err) {
      el.scroll.innerHTML = `<p class="frame-note">Не удалось загрузить manifest.json (${err.message}).</p>`;
      return;
    }
    const groups = new Map();
    for (const s of manifest.screens) groups.set(s.group || 'Экраны', [...(groups.get(s.group || 'Экраны') || []), s]);
    for (const [name, list] of groups) {
      el.select.append(h('optgroup', { label: name }, ...list.map((s) => h('option', { value: s.id, textContent: s.title }))));
    }
    el.pick.disabled = true;
    // marks in the screen list: approved, waiting for the stakeholder's pick of a variant, waiting for approval
    const markScreens = () => {
      const status = new Map((plan?.groups || []).flatMap((g) => g.items).map((i) => [i.id, i.status]));
      for (const o of el.select.querySelectorAll('option')) {
        const s = screenById(o.value); if (!s) continue;
        const st = status.get(s.id), pick = (s.variants || []).length > 1;
        o.textContent = st === 'согласован' ? `✓ ${s.title}`
          : pick ? `◆ ${s.title} — выбрать вариант`
          : st === 'ждёт согласования' ? `● ${s.title} — ждёт согласования`
          : `○ ${s.title} — в работе`;
      }
    };
    markScreens();
    getText('plan.json').then((t) => { plan = JSON.parse(t); markScreens(); if (side === 'plan') renderSide(); }).catch(() => {});
    initComments();
    await render(location.hash.slice(1) || manifest.start);
    for (const sc of manifest.screens) { // warm the rest
      for (const v of sc.variants || [{}]) {
        getText(v.file || sc.file || `screens/${sc.id}.html`).catch(() => {});
        if (v.layout || sc.layout) getText(`layouts/${v.layout || sc.layout}.html`).catch(() => {});
      }
    }
  })();
})();
