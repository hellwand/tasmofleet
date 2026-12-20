// Strips that scroll sideways on a phone: the tab rows (nav.utabs) and the filter chips (.dv-chips).
// Three things, all on the strip itself and never on the page (no inline script: CSP forbids it):
//  1. Bring the current tab or chip into view on load, so the one that is selected is never cut off
//     at the edge.
//  2. Centre the tab or chip that has keyboard focus in the strip: the browser's own focus scroll leaves
//     a control that shows a sliver at the edge where it is, its centre then lies under what follows the strip
//     (WCAG 2.4.11, the Filters button on the Devices list), and the fade of #1079 cuts its end.
//  3. Say which side has more: data-more-start / data-more-end on a strip that overflows and is not
//     at that end. app.css fades that edge (#1079), so a tab that is out of sight can be found. A strip
//     that does not scroll sideways (the Devices list's chips wrap from 45rem) gets neither attribute.
//  3. Keep a chip or tab that takes the keyboard focus whole inside the strip and clear of the fade
//     (WCAG 2.4.11, #1274): the browser scrolls a focused element into view only when none of it shows.
// Without JavaScript there is no fade; the strip still scrolls.
//
// The same file also drives the sticky page heads (#1305, #1243, the last block below): a head with a sentinel before it
// sticks and shrinks to one line once the page is scrolled past the sentinel.
(function () {
  "use strict";
  var STRIPS = "nav.utabs, .dv-chips";
  // the selected one: aria-current="page" on a tab or a link chip, "true" on a button chip
  var CURRENT = '[aria-current]:not([aria-current="false"])';

  function scrolls(strip) {
    var x = getComputedStyle(strip).overflowX;
    return (
      (x === "auto" || x === "scroll") &&
      strip.scrollWidth > strip.clientWidth + 1
    );
  }

  function strips(root) {
    var out = [];
    if (root.matches && root.matches(STRIPS)) out.push(root);
    if (root.querySelectorAll)
      out.push.apply(out, root.querySelectorAll(STRIPS));
    return out;
  }

  function flag(strip, name, on) {
    if (on) strip.setAttribute(name, "");
    else strip.removeAttribute(name);
  }

  // mark sets the two attributes from where the strip is scrolled to. 1 px of slack: scrollLeft is
  // fractional on a high-density screen and the end of the strip is then never reached exactly.
  function mark(strip) {
    var more = scrolls(strip);
    var max = strip.scrollWidth - strip.clientWidth;
    flag(strip, "data-more-start", more && strip.scrollLeft > 1);
    flag(strip, "data-more-end", more && strip.scrollLeft < max - 1);
  }

  // The strip's own width changes without the window changing: the sticky device head (the last block) shrinks to one
  // line and the tabs get what the name and the buttons leave. A ResizeObserver per strip keeps the current tab in
  // sight and the fade flags true then, and on any other change of the strip's width (not a scroll listener).
  var sizes =
    typeof ResizeObserver === "function"
      ? new ResizeObserver(function (entries) {
          entries.forEach(function (e) {
            reveal(e.target);
          });
        })
      : null;

  function reveal(root) {
    strips(root).forEach(function (strip) {
      if (sizes) sizes.observe(strip); // observing a strip again is a no-op
      var cur = strip.querySelector(CURRENT);
      if (cur && scrolls(strip)) {
        var s = strip.getBoundingClientRect();
        var c = cur.getBoundingClientRect();
        // centre the current one; the browser clamps at both ends
        strip.scrollLeft += c.left - s.left - (s.width - c.width) / 2;
      }
      mark(strip);
    });
  }

  function all() {
    reveal(document);
  }
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", all);
  } else {
    all();
  }
  // fonts change tab widths; measure again once they are in
  if (document.fonts && document.fonts.ready) document.fonts.ready.then(all);

  // a swap brings new strips (every swap, out of band ones included, fires htmx:load on what it
  // inserts); only a swap that is or holds a strip is worth the walk (#1059)
  document.body.addEventListener("htmx:load", function (e) {
    var t = e.target;
    if (
      t instanceof Element &&
      (t.matches(STRIPS) || t.querySelector(STRIPS))
    ) {
      reveal(t);
    }
  });

  var queued = false;
  function later(fn) {
    if (queued) return;
    queued = true;
    requestAnimationFrame(function () {
      queued = false;
      fn();
    });
  }
  // the width of the window, and with it what a strip hides, changes (rotating a phone)
  window.addEventListener("resize", function () {
    later(function () {
      strips(document).forEach(mark);
    });
  });
  // Tab onto a chip that is half in the strip: the browser leaves the strip where it is, so the person sees a few
  // pixels of it inside the fade and the control next to the strip lies over its centre. scrollIntoView does the
  // scroll; app.css gives the strip scroll-padding-inline of the fade's width, so the chip lands clear of the
  // fade. :focus-visible only: a mouse press focuses a link too, and moving the strip under the pointer then could
  // lose the click. block "nearest" leaves the vertical position to the browser (the root's scroll-padding-block
  // keeps it clear of the bars).
  document.addEventListener("focusin", function (e) {
    var t = e.target;
    if (!(t instanceof Element) || !t.matches(":focus-visible")) return;
    var strip = t.closest(STRIPS);
    if (strip && scrolls(strip))
      t.scrollIntoView({ block: "nearest", inline: "nearest" });
  });
  // scroll does not bubble; capturing it on the document covers a strip that arrives later too
  document.addEventListener(
    "scroll",
    function (e) {
      var t = e.target;
      if (t instanceof Element && t.matches(STRIPS))
        later(function () {
          mark(t);
        });
    },
    true,
  );
  // Only keyboard focus (:focus-visible) acts, and only the strip's own scroll position changes: no state, no timer.
  document.addEventListener(
    "focusin",
    function (e) {
      var el = e.target;
      var strip = el instanceof Element && el.closest(STRIPS);
      if (!strip || !el.matches(":focus-visible") || !scrolls(strip)) return;
      var s = strip.getBoundingClientRect();
      var c = el.getBoundingClientRect();
      // Centre it like the current one: the browser clamps at both ends, so the control ends clear of the fade
      // that app.css puts on an end with more (no copy of its width here).
      strip.scrollLeft += c.left - s.left - (s.width - c.width) / 2;
    },
    true,
  );
})();

// Sticky page heads (#1305: the device head). The markup is a sentinel (data-stick-sentinel) followed by the head (data-stick). The
// sentinel is a 1 px element that app.css shifts up by the top bar's height, so it leaves the window at the moment the
// head would touch the bar: the script holds no pixel value. Then it sets data-stuck on the head and --stick-lost, the
// height the head lost by shrinking, which app.css gives back as a bottom margin so the content below does not move
// (a move would let scroll anchoring pull the sentinel back into view, and the head would unstick and stick again).
// IntersectionObserver only: no scroll listener, no timer. State: data-stuck and --stick-lost exist exactly while the
// sentinel is above the window; both are derived from the geometry again on every load, swap and resize, never stored.
// Without IntersectionObserver the head stays in the flow as before.
(function () {
  "use strict";
  if (!("IntersectionObserver" in window)) return;
  var SENTINEL = "[data-stick-sentinel]";

  function headOf(sentinel) {
    var h = sentinel.nextElementSibling;
    return h && h.hasAttribute("data-stick") ? h : null;
  }

  // fit sets the stuck state and measures what the shrunken head lost. The measure is synchronous (no paint between the
  // two layouts), with scroll anchoring off so the layout in between cannot move the scroll position.
  function fit(head) {
    var root = document.documentElement;
    var before = root.style.overflowAnchor;
    root.style.overflowAnchor = "none";
    head.removeAttribute("data-stuck");
    head.style.removeProperty("--stick-lost");
    // getBoundingClientRect, not offsetHeight: the height is fractional on a zoomed or high-density screen and a rounded
    // value would leave the content a fraction of a pixel off
    var full = head.getBoundingClientRect().height;
    head.setAttribute("data-stuck", "");
    head.style.setProperty(
      "--stick-lost",
      Math.max(0, full - head.getBoundingClientRect().height) + "px",
    );
    // Lay the margin out before anchoring is on again: the last layout was the short head without its margin, and from
    // there the browser took the margin for content that grew and scrolled the page by what the head lost (#1744).
    head.getBoundingClientRect();
    root.style.overflowAnchor = before;
  }

  function release(head) {
    head.removeAttribute("data-stuck");
    head.style.removeProperty("--stick-lost");
  }

  var io = new IntersectionObserver(function (entries) {
    entries.forEach(function (e) {
      var head = headOf(e.target);
      if (!head) return;
      // above the window, not below it: a sentinel below (a short page) means the head is where it was
      if (!e.isIntersecting && e.boundingClientRect.top < 0) fit(head);
      else release(head);
    });
  });

  // A boosted navigation or a history restore swaps the page: the old sentinels are gone, the new ones are not watched.
  // Watching again from the document ends every state that belonged to a node that left.
  function watch() {
    io.disconnect();
    document.querySelectorAll(SENTINEL).forEach(function (s) {
      io.observe(s);
    });
  }

  // a stuck head is measured again when its content or the window changes
  var queued = false;
  function refit() {
    if (queued) return;
    queued = true;
    requestAnimationFrame(function () {
      queued = false;
      document.querySelectorAll("[data-stick][data-stuck]").forEach(fit);
    });
  }

  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", watch);
  } else {
    watch();
  }
  if (document.fonts && document.fonts.ready) document.fonts.ready.then(refit);
  window.addEventListener("resize", refit);
  document.body.addEventListener("htmx:load", function (e) {
    var t = e.target;
    if (!(t instanceof Element)) return;
    if (t.matches(SENTINEL) || t.querySelector(SENTINEL)) watch();
    // the live refresh swaps #devhd inside the head: its notes may have changed the height
    if (t.closest("[data-stick][data-stuck]")) refit();
  });
})();

// The sticky blocks of the Activity and New update pages (#1487, #1243, #1146): the list's head (.stick-head), a
// transaction's head with its progress (.upd-top) and the picker's head (.upd-pick-head, sticky at every width) are
// plain position: sticky, no sentinel and no compact state, and their height varies
// with the content. A focused control must scroll clear of them like of the device head's line, so their height is
// measured here into --stick-block-h on the root and app.css adds it to scroll-padding-block-start (the same rule as
// --stick-h). ResizeObserver, no scroll listener; a block that is not sticky at the current width (the Activity heads below 45rem) measures 0.
(function () {
  "use strict";
  if (typeof ResizeObserver !== "function") return;
  var BLOCK = ".stick-head, .upd-top, .upd-pick-head";
  var root = document.documentElement;
  var ro = new ResizeObserver(function () {
    var h = 0;
    document.querySelectorAll(BLOCK).forEach(function (el) {
      if (getComputedStyle(el).position === "sticky") h = Math.max(h, el.getBoundingClientRect().height);
    });
    root.style.setProperty("--stick-block-h", h + "px");
  });
  function watch() {
    ro.disconnect();
    document.querySelectorAll(BLOCK).forEach(function (el) {
      ro.observe(el);
    });
  }
  if (document.readyState === "loading") {
    document.addEventListener("DOMContentLoaded", watch);
  } else {
    watch();
  }
  document.body.addEventListener("htmx:load", watch);
})();
