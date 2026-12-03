// Transaction page helpers. The page refreshes itself (job events, every 3 s while it runs): the server answers with
// the whole body, and this file puts in only the parts that changed (the elements with data-v, a hash of the part's
// HTML; htmx's hx-select-oob names them), so keyboard focus, a text selection and the open log's scroll position stay,
// and the live region is one element that outlives every refresh (#1076). A click on a device's row opens its log
// without leaving the page: the selection is the ?job= of the address, kept with replaceState, and the page does not
// move (#1243). The open log keeps its scroll position (and follows new lines for a reader who is at its end), and
// "Copy log" copies its lines. Without this file the page still works: every row is a link, and a refresh replaces
// nothing (the page is read again by a reload).
(function () {
  "use strict";
  var saved = null;
  // what the answer in hand holds (id -> data-v, the live region's text), null while no refresh is being swapped
  var incoming = null;
  var logSaved = null; // the open log's scroll, kept over its swap
  var focusAt = null; // the row part that had the focus before a swap
  var anchor = null; // the clicked row, its log's job and where it stood in the window: the swap puts it back there

  function txnOf(el) {
    return el && el.closest ? el.closest("#txn") : null;
  }

  function currentJob() {
    var m = /[?&]job=(\d+)/.exec(location.search);
    return m ? m[1] : "";
  }

  // The refresh asks for the log that is open now, not for the one the page was drawn with (the selection is the address).
  document.addEventListener("htmx:configRequest", function (e) {
    var d = e.detail;
    var job = currentJob();
    if (!d || !job || !txnOf(d.elt) || typeof d.path !== "string") {
      return;
    }
    d.path = /[?&]job=\d+/.test(d.path)
      ? d.path.replace(/([?&])job=\d+/, "$1job=" + job)
      : d.path + (d.path.indexOf("?") < 0 ? "?" : "&") + "job=" + job;
  });

  document.addEventListener("htmx:beforeSwap", function (e) {
    var d = e.detail;
    var target = d && d.target;
    if (!target || target.id !== "txn" || !window.htmx) {
      return;
    }
    // An answer for the log that was open when it was asked for: the person has chosen another since, so it is dropped
    // (the choice has its own request on its way).
    var path = (d.pathInfo && (d.pathInfo.finalRequestPath || d.pathInfo.requestPath)) || "";
    var asked = /[?&]job=(\d+)/.exec(path);
    var job = currentJob();
    if (job && asked && asked[1] !== job) {
      d.shouldSwap = false;
      incoming = null;
      return;
    }
    var doc = new DOMParser().parseFromString(d.serverResponse || "", "text/html");
    var top = doc.getElementById("txn-top");
    var now = document.getElementById("txn-top");
    // Another skeleton (a plan that started, a log that appeared): the body is drawn again as a whole.
    if (
      top &&
      (!now || now.getAttribute("data-shape") !== top.getAttribute("data-shape"))
    ) {
      d.shouldSwap = false;
      incoming = null;
      var live = doc.getElementById("txn-live");
      if (live) {
        var cur = document.getElementById("txn-live");
        if (cur && cur.textContent !== live.textContent) {
          cur.textContent = live.textContent;
        }
        live.remove();
      }
      target.innerHTML = doc.body.innerHTML;
      window.htmx.process(target);
      window.htmx.trigger(target, "htmx:afterSwap", {});
      window.htmx.trigger(target, "htmx:afterSettle", {});
      return;
    }
    incoming = {};
    doc.querySelectorAll("[data-v]").forEach(function (el) {
      incoming[el.id] = el.getAttribute("data-v");
    });
    var liveIn = doc.getElementById("txn-live");
    if (liveIn) {
      incoming["txn-live"] = liveIn.textContent;
    }
    var a = document.activeElement;
    var row = a && a.closest ? a.closest(".upd-row") : null;
    focusAt = row
      ? { id: row.id, sel: a.classList.contains("upd-row-pick") ? ".upd-row-pick" : ".upd-row-dev" }
      : null;
  });

  // A part that did not change is not swapped; one that did gets its new hash.
  document.addEventListener("htmx:oobBeforeSwap", function (e) {
    var d = e.detail;
    var t = d && d.target;
    if (!incoming || !t || !(t.id in incoming)) {
      return;
    }
    var now = t.id === "txn-live" ? t.textContent : t.getAttribute("data-v");
    if (now === incoming[t.id]) {
      d.shouldSwap = false;
      return;
    }
    if (t.id !== "txn-live") {
      t.setAttribute("data-v", incoming[t.id]);
    }
    if (t.id === "log-lines") {
      logSaved = {
        atBottom: t.scrollHeight - t.scrollTop - t.clientHeight < 8,
        top: t.scrollTop,
      };
    }
  });

  document.addEventListener("htmx:oobAfterSwap", function (e) {
    var t = e.detail && e.detail.target;
    if (t && t.id === "log-lines" && logSaved) {
      t.scrollTop = logSaved.atBottom ? t.scrollHeight : logSaved.top;
      logSaved = null;
    }
  });

  document.addEventListener("htmx:afterSwap", function (e) {
    var d = e.detail;
    var txn = d && d.target && d.target.id === "txn" ? d.target : null;
    if (!txn || !incoming) {
      return;
    }
    incoming = null;
    // the focus was on a row part that this swap replaced
    var a = document.activeElement;
    if (focusAt && (!a || a === document.body || !document.contains(a))) {
      var el = document.querySelector("#" + focusAt.id + " " + focusAt.sel);
      if (el) {
        el.focus({ preventScroll: true });
      }
    }
    focusAt = null;
    // the clicked row stays where the person's eyes are, whatever moved above it (a phone's log between the rows)
    if (anchor) {
      var row = document.getElementById(anchor.id);
      if (row) {
        var dy = row.getBoundingClientRect().top - anchor.top;
        if (dy) {
          window.scrollBy(0, dy);
        }
      }
    }
  });

  // The anchor ends with the answer to the click: a refresh that was on its way when the person clicked is aborted by the
  // click's own request (hx-sync replace) and ends here too, but it asked for the log that was open before, or was
  // aborted (status 0); neither is the answer the anchor waits for. A request that never got an answer ends it as well.
  document.addEventListener("htmx:afterRequest", function (e) {
    var d = e.detail;
    if (!anchor || !d || !txnOf(d.elt)) {
      return;
    }
    var path = (d.pathInfo && (d.pathInfo.finalRequestPath || d.pathInfo.requestPath)) || "";
    var asked = /[?&]job=(\d+)/.exec(path);
    var aborted = !d.xhr || d.xhr.status === 0;
    if (!aborted && asked && asked[1] === anchor.job) {
      anchor = null;
    }
  });
  ["htmx:sendError", "htmx:timeout"].forEach(function (name) {
    document.addEventListener(name, function (e) {
      if (e.detail && txnOf(e.detail.elt)) {
        anchor = null;
      }
    });
  });

  // Opening a log is no page load: the address and the log change, the page stays where it is. A click that asks for
  // something else (a new tab, the middle button) is the browser's.
  document.addEventListener("click", function (e) {
    var el = e.target instanceof Element ? e.target : null;
    var pick = el && el.closest("a.upd-row-pick");
    var txn = txnOf(pick);
    if (!pick || !txn || !window.htmx || !window.history.replaceState) {
      return;
    }
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) {
      return;
    }
    e.preventDefault();
    var row = pick.closest(".upd-row");
    var href = pick.getAttribute("href");
    var chosen = /[?&]job=(\d+)/.exec(href);
    anchor = { id: row.id, top: row.getBoundingClientRect().top, job: chosen ? chosen[1] : "" };
    window.history.replaceState(window.history.state, "", href);
    window.htmx.trigger(txn, "sse:resync");
  });

  // A page opened with a log (a link, Back, a reload) shows its row: when it lies outside the window it is brought in.
  window.addEventListener("load", function () {
    var cur = document.querySelector('#txn .upd-row[aria-current="true"]');
    if (!cur) {
      return;
    }
    var r = cur.getBoundingClientRect();
    if (r.top < 0 || r.bottom > window.innerHeight) {
      cur.scrollIntoView({ block: "center" });
    }
  });

  // A swap that replaces a container with the log in it (the log is drawn scrolled to the top in between, #594).
  document.addEventListener("htmx:beforeSwap", function (e) {
    var target = e.detail && e.detail.target;
    var log =
      target && target.id !== "txn" && target.querySelector && target.querySelector("#log-lines");
    saved = log
      ? {
          atBottom: log.scrollHeight - log.scrollTop - log.clientHeight < 8,
          top: log.scrollTop,
        }
      : null;
  });

  // afterSwap, not afterSettle: the log is drawn scrolled to the top in between (#594)
  document.addEventListener("htmx:afterSwap", function (e) {
    var target = e.detail && e.detail.target;
    var log =
      target && target.querySelector && target.querySelector("#log-lines");
    if (!log || !saved) {
      return;
    }
    log.scrollTop = saved.atBottom ? log.scrollHeight : saved.top;
    saved = null;
  });

  document.addEventListener("click", function (e) {
    var el = e.target instanceof Element ? e.target : null;
    var copy = el && el.closest("[data-copy]");
    if (!copy) {
      return;
    }
    var box = document.querySelector(copy.getAttribute("data-copy"));
    if (!box || !navigator.clipboard) {
      return;
    }
    // one element per log line, its parts (time, text) apart: the copy keeps both and the line breaks
    var text = Array.prototype.map
      .call(box.querySelectorAll(".upd-log-line"), function (line) {
        return Array.prototype.map
          .call(line.children, function (c) {
            return c.textContent;
          })
          .join("  ");
      })
      .join("\n");
    navigator.clipboard.writeText(text).then(function () {
      copy.textContent = "Copied";
      setTimeout(function () {
        copy.textContent = "Copy log";
      }, 1500);
    });
  });
})();
