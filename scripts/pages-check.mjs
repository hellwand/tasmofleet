// Guards of the website's pictures (#859). The website's screenshots and update animation are build output of
// `make pages` (the demo-media run), never committed copies: a copy only changes when somebody remembers to renew
// it, and the project page showed the UI of 0.28.0 next to a demo of 0.37.0. The same holds for the favicon, the
// wordmarks and the fonts: make pages copies them from assets/branding and internal/web/static, so site/ has no
// assets/ of its own.
//
//   node scripts/pages-check.mjs --source [site]   fails when the website's source tree holds a picture or an assets/
//   node scripts/pages-check.mjs <pagesDir>        fails when index.html, or a stylesheet it links, needs a file the
//                                                  Pages artifact lacks or has empty (a failed run must not publish
//                                                  a broken page)
import { existsSync, readFileSync, readdirSync, statSync } from "node:fs";
import { join, relative, extname, dirname } from "node:path";

const pictures = new Set([".png", ".webp", ".jpg", ".jpeg", ".gif", ".avif"]);

/** committedPictures lists the raster pictures under dir (relative paths). */
export function committedPictures(dir) {
  const found = [];
  const walk = (d) => {
    for (const e of readdirSync(d, { withFileTypes: true })) {
      const p = join(d, e.name);
      if (e.isDirectory()) walk(p);
      else if (pictures.has(extname(e.name).toLowerCase())) found.push(relative(dir, p));
    }
  };
  walk(dir);
  return found.sort();
}

/** committedAssets lists the files under dir/assets (relative paths): make pages fills assets/ itself. */
export function committedAssets(dir) {
  const assets = join(dir, "assets");
  if (!existsSync(assets)) return [];
  const found = [];
  const walk = (d) => {
    for (const e of readdirSync(d, { withFileTypes: true })) {
      const p = join(d, e.name);
      if (e.isDirectory()) walk(p);
      else found.push(relative(dir, p));
    }
  };
  walk(assets);
  return found.sort();
}

// The local file a link names, relative to base, or null for an outside link, an anchor or the page itself.
function localFile(base, raw) {
  const link = raw.split(/[?#]/)[0];
  if (link === "" || link === "./" || /^([a-z][a-z0-9+.-]*:|\/\/)/i.test(link)) return null;
  return join(base, link);
}

// problem says why file cannot serve the page: missing or empty; null when it is fine.
function problem(file) {
  if (!existsSync(file)) return "missing";
  if (statSync(file).isFile() && statSync(file).size === 0) return "empty";
  return null;
}

/** missingLinks lists the local files index.html of dir links (src and href), and those the stylesheets it links
 * load with url(), that are absent or empty. */
export function missingLinks(dir) {
  const html = readFileSync(join(dir, "index.html"), "utf8");
  const bad = [];
  for (const m of html.matchAll(/\b(?:src|href)="([^"]*)"/g)) {
    const file = localFile(dir, m[1]);
    if (file === null) continue;
    const link = relative(dir, file);
    const p = problem(file);
    if (p) {
      bad.push(`links ${link} (${p})`);
      continue;
    }
    if (extname(file) !== ".css") continue;
    const css = readFileSync(file, "utf8");
    for (const u of css.matchAll(/url\(\s*["']?([^"')]+)["']?\s*\)/g)) {
      const f = localFile(dirname(file), u[1]);
      const q = f === null ? null : problem(f);
      if (q) bad.push(`${link} loads ${relative(dir, f)} (${q})`);
    }
  }
  return [...new Set(bad)];
}

if (process.argv[1] === new URL(import.meta.url).pathname) {
  const args = process.argv.slice(2);
  let failures;
  if (args[0] === "--source") {
    const dir = args[1] ?? "site";
    failures = [
      ...committedPictures(dir).map((f) => `${dir}/${f}: a committed picture; make pages generates them`),
      ...committedAssets(dir).map((f) => `${dir}/${f}: a committed copy; make pages fills assets/ (see the Makefile)`),
    ];
  } else if (args.length === 1) {
    failures = missingLinks(args[0]).map((f) => `${args[0]}/index.html ${f}`);
  } else {
    console.error("usage: pages-check.mjs --source [site] | <pagesDir>");
    process.exit(2);
  }
  for (const f of failures) console.error(`pages-check: ${f}`);
  process.exit(failures.length ? 1 : 0);
}
