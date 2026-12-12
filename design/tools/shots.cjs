// Screenshots of every variant of a screen, for review: node tools/shots.cjs <screen id> <out dir> [height]
// Serves src/ itself; needs Chrome and playwright-core (PLAYWRIGHT_CORE=<its path> when it is not installed here).
const http = require('http'), fs = require('fs'), path = require('path');
const { chromium } = require(process.env.PLAYWRIGHT_CORE || 'playwright-core');
const [id, out, height = '1500'] = process.argv.slice(2);
const src = path.join(__dirname, '..', 'src');
const TYPES = { '.html': 'text/html', '.js': 'text/javascript', '.css': 'text/css', '.json': 'application/json', '.webp': 'image/webp', '.png': 'image/png' };
const server = http.createServer((req, res) => {
  const p = decodeURIComponent(req.url.split(/[?#]/)[0]);
  if (p === '/') { res.setHeader('content-type', 'text/html; charset=utf-8'); return res.end(fs.readFileSync(path.join(src, 'index.html'))); }
  const f = path.join(src, p);
  if (!f.startsWith(src) || !fs.existsSync(f)) { res.statusCode = 404; return res.end(); }
  res.setHeader('content-type', TYPES[path.extname(f)] || 'application/octet-stream'); res.end(fs.readFileSync(f));
});
server.listen(0, async () => {
  const base = `http://localhost:${server.address().port}/`;
  const screen = JSON.parse(fs.readFileSync(path.join(src, 'manifest.json'), 'utf8')).screens.find((s) => s.id === id);
  if (!screen) { console.error(`no screen ${id}`); process.exit(1); }
  fs.mkdirSync(out, { recursive: true });
  const browser = await chromium.launch({ channel: 'chrome' });
    for (const v of screen.variants || [{ id: '' }]) {
      const page = await browser.newPage({ viewport: { width: 1440, height: Number(height) } });
      const errors = []; page.on('pageerror', (e) => errors.push(e.message));
      await page.goto(`${base}#${id}${v.id ? `--${v.id}` : ''}`); await page.waitForTimeout(3200);
      await page.evaluate(() => document.getElementById('rig-fold').click()); await page.waitForTimeout(300);
      const file = path.join(out, `${id}${v.id ? `--${v.id}` : ''}.png`);
      await page.screenshot({ path: file }); console.log(file, errors.length ? errors : '');
      await page.close();
    }
  await browser.close(); server.close();
});
