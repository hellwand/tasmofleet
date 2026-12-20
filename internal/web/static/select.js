// Device picker: "select all" checkboxes (with the indeterminate state), the
// quick selectors and the bulk bar. Without this file the same buttons are
// plain submit buttons that reload the page with the selection made on the
// server, so nothing depends on it. No inline script: CSP forbids that.
//
// The device list renders every device twice, as a table row and as a phone
// card (CSS shows one); both boxes carry the device id as their value. A
// device counts once, and ticking one box ticks its twin, so the selection
// survives a switch between the two layouts (and the server counts a posted
// id once).
(function () {
  "use strict";

  // The sentences this file writes (#1513): each count form is one whole sentence with {placeholders}, never a
  // noun with an "s" or a clause glued on, so a later translation gets complete texts. The server renders the same
  // sentences before this script runs (devices.templ, transactions.templ, fleetbackups.templ).
  var MSG = {
    selectedOf: "{n} of {total} selected",
    devicesSelectedOne: "1 device selected",
    devicesSelectedMany: "{n} devices selected",
    selected: "{n} selected",
    selectedHidden: "{n} selected ({hidden} hidden by the filter)",
    pushHintOne:
      "Push upload is for ESP32 devices only. 1 selected device is an ESP8266 or of unknown type and downloads its file instead.",
    pushHintMany:
      "Push upload is for ESP32 devices only. {n} selected devices are ESP8266 or of unknown type and download their files instead.",
    notOnlineOne: "it is not online",
    notOnlineAll: "none of them is online",
    unreachableOne: "1 offline: device actions skip it",
    unreachableMany: "{n} offline: device actions skip them",
    imageChip:
      "Custom firmware that does not fit the chip of every selected device cannot be chosen. A device whose chip is unknown fits none.",
  };
  function say(sentence, values) {
    return sentence.replace(/\{(\w+)\}/g, function (_, k) {
      return String(values[k]);
    });
  }
  // the texts by count: pure, so scripts/select-js.test.mjs checks each full sentence
  var msg = {
    selectedOf: function (n, total) {
      return say(MSG.selectedOf, { n: n, total: total });
    },
    devicesSelected: function (n) {
      return n === 1 ? MSG.devicesSelectedOne : say(MSG.devicesSelectedMany, { n: n });
    },
    selected: function (n, hidden) {
      return hidden > 0
        ? say(MSG.selectedHidden, { n: n, hidden: hidden })
        : say(MSG.selected, { n: n });
    },
    pushHint: function (bad) {
      if (bad === 0) {
        return "";
      }
      return bad === 1 ? MSG.pushHintOne : say(MSG.pushHintMany, { n: bad });
    },
    // down of the n selected devices do not answer
    barNote: function (down, n) {
      if (down === 0) {
        return "";
      }
      if (down === n) {
        return n === 1 ? MSG.notOnlineOne : MSG.notOnlineAll;
      }
      return down === 1 ? MSG.unreachableOne : say(MSG.unreachableMany, { n: down });
    },
  };
  if (typeof module === "object" && module.exports) {
    module.exports = { MSG: MSG, msg: msg };
  }
  if (typeof document === "undefined") {
    return; // under Node, for the test of the texts above
  }

  // A [data-select-scope] is a selection of its own inside a larger form: the backups of deleted
  // devices sit in the settings form of Devices, Backups, next to the device table, and the two
  // must not count each other's boxes. A list inside a scope belongs to it, whatever form wraps it.
  function picker(el) {
    return (
      el.closest("[data-select-scope]") ||
      el.closest("form") ||
      document.getElementById(el.getAttribute("data-picker") || "")
    );
  }
  function allBoxes(form) {
    return Array.prototype.slice.call(
      form.querySelectorAll(
        'input[type="checkbox"][name="id"]:not(:disabled), input[type="checkbox"][name="device"]:not(:disabled)',
      ),
    );
  }
  // one box per device: the first (the table row's; a card's twin follows it)
  function boxes(form) {
    var seen = {};
    return allBoxes(form).filter(function (b) {
      var k = b.name + "=" + b.value;
      if (seen[k]) {
        return false;
      }
      seen[k] = true;
      return true;
    });
  }
  // tick every box of the same device as b
  function twin(form, b) {
    allBoxes(form).forEach(function (x) {
      if (x !== b && x.name === b.name && x.value === b.value) {
        x.checked = b.checked;
      }
    });
  }
  // A row the filter hides carries hidden (the contract of [data-select-filter], below). Select all and the quick picks act
  // on shown rows only, so a pick made on a filtered list never ticks or clears a row the person cannot see; the
  // rows hidden by the filter keep whatever they had, and the count names the selected ones among them.
  function shown(b) {
    var r = rowOf(b);
    // a device card in a folded location block (#1732) is hidden too, though it is no row
    return !(r && r.hidden) && !b.closest("[data-grp-row][hidden]");
  }
  function setAll(form, checked) {
    allBoxes(form).forEach(function (b) {
      if (shown(b)) {
        b.checked = checked;
      }
    });
  }
  // A [data-select-keep] scope keeps its selection across pages and filter changes (#1198): the table shows one page of a
  // filtered list, a filter change or a page turn is a new page load, so the ticks cannot live in the boxes. The scope's own
  // set of ids does, mirrored in sessionStorage under the page's path without its query (a filter change keeps the key; the
  // tab's end is the selection's end). The page names every id of the filtered list and of the fleet in a
  // [data-select-ids] element of the scope (data-filtered, data-fleet): "Select all N filtered" takes the first, the
  // second drops an id whose device is gone. Where storage is refused the set lives in memory only: a navigation loses
  // it, per page as before. Ids that are not on the page post as hidden inputs at submit, and the submit ends the set.
  var keeps = new WeakMap(); // scope -> {set, key, filtered, fleet}
  function keepState(scope) {
    if (!scope || !scope.hasAttribute || !scope.hasAttribute("data-select-keep")) {
      return null;
    }
    var k = keeps.get(scope);
    var fresh = !k;
    if (fresh) {
      k = { set: new Set(), key: "tf-select:" + location.pathname, filtered: [], fleet: null };
      keeps.set(scope, k);
      try {
        var saved = JSON.parse(sessionStorage.getItem(k.key) || "[]");
        if (Array.isArray(saved)) {
          saved.forEach(function (id) {
            if (typeof id === "string") {
              k.set.add(id);
            }
          });
        }
      } catch (err) {
        // storage refused or unreadable: the selection is per page
      }
    }
    var ids = scope.querySelector("[data-select-ids]");
    var pruned = false;
    if (ids) {
      var list = function (name) {
        return (ids.getAttribute(name) || "").split(",").filter(Boolean);
      };
      k.filtered = list("data-filtered");
      k.fleet = new Set(list("data-fleet"));
      Array.from(k.set).forEach(function (id) {
        if (!k.fleet.has(id)) {
          k.set.delete(id); // the device is gone
          pruned = true;
        }
      });
    }
    if (fresh || pruned) {
      keepSave(k);
      keepApply(scope, k);
    }
    return k;
  }
  function keepSave(k) {
    try {
      if (k.set.size > 0) {
        sessionStorage.setItem(k.key, JSON.stringify(Array.from(k.set)));
      } else {
        sessionStorage.removeItem(k.key);
      }
    } catch (err) {
      // see keepState
    }
  }
  // the boxes of the page show the set
  function keepApply(scope, k) {
    allBoxes(scope).forEach(function (b) {
      b.checked = k.set.has(b.value);
    });
  }
  // the set takes what the person ticked on this page
  function keepFromPage(scope, k) {
    allBoxes(scope).forEach(function (b) {
      if (b.checked) {
        k.set.add(b.value);
      } else {
        k.set.delete(b.value);
      }
    });
    keepSave(k);
  }
  function sync(form) {
    var list = boxes(form);
    var keep = keepState(form);
    var n = list.filter(function (b) {
      return b.checked;
    }).length;
    var inView = list.filter(shown);
    var nView = inView.filter(function (b) {
      return b.checked;
    }).length;
    var hid = n - nView;
    if (keep) {
      n = keep.set.size;
      hid = Array.from(keep.set).filter(function (id) {
        return keep.filtered.indexOf(id) < 0;
      }).length;
    }
    form.querySelectorAll("[data-select-all]").forEach(function (all) {
      all.checked = inView.length > 0 && nView === inView.length;
      all.indeterminate = nView > 0 && nView < inView.length;
    });
    document.querySelectorAll("[data-select-count]").forEach(function (c) {
      c.textContent = msg.selectedOf(n, list.length);
    });
    // "Select all N" of the device list's bulk bar: N is every device of the list, after a list swap too
    form.querySelectorAll("[data-select-total]").forEach(function (c) {
      c.textContent = String(list.length);
    });
    form.querySelectorAll("[data-bar-count]").forEach(function (c) {
      c.textContent = String(n);
    });
    form.querySelectorAll("[data-bar-label]").forEach(function (c) {
      c.textContent = msg.devicesSelected(n);
    });
    // The count, said politely when it changes (#1076): a persistent region beside the bar (the bar is hidden at none,
    // and a region that its first change unhides is not reliably read). Nothing is written while none was ever
    // selected, so a page load says nothing, and an equal text is not written again (a rewrite would be read again).
    form.querySelectorAll("[data-bar-live]").forEach(function (c) {
      var said = msg.devicesSelected(n);
      if ((n === 0 && c.textContent === "") || c.textContent === said) {
        return;
      }
      c.textContent = said;
    });
    // " (3)" after the label of a button that acts on the selection
    form.querySelectorAll("[data-select-suffix]").forEach(function (c) {
      c.textContent = n === 0 ? "" : " (" + n + ")";
    });
    // Selected rows the filter hides still post: the count says so, and the plan below counts them too.
    form.querySelectorAll("[data-select-n]").forEach(function (c) {
      var said = msg.selected(n, hid);
      if (c.textContent !== said) {
        c.textContent = said; // a text that is the same is not written again: a live region would read it again
      }
    });
    // The Backups card (#1198): the selection line, "Select all N filtered" once this page is ticked whole and the filtered
    // list has more, and Clear (the only way to drop a selected device that the filter hides)
    if (keep) {
      var whole = inView.length > 0 && nView === inView.length;
      var more =
        keep.filtered.length > inView.length &&
        keep.filtered.some(function (id) {
          return !keep.set.has(id);
        });
      form.querySelectorAll("[data-select-bar]").forEach(function (c) {
        c.hidden = n === 0;
      });
      form.querySelectorAll("[data-select-filtered]").forEach(function (c) {
        c.hidden = !(whole && more);
      });
      form.querySelectorAll("[data-select-filtered-n]").forEach(function (c) {
        c.textContent = String(keep.filtered.length);
      });
    }
    form.querySelectorAll("[data-select-empty]").forEach(function (c) {
      c.hidden = list.length === 0 || inView.length > 0;
    });
    // the plan of a new update: devices, the different firmware files, the estimated time
    form.querySelectorAll("[data-plan-devices]").forEach(function (el) {
      el.textContent = String(n);
    });
    form.querySelectorAll("[data-plan-files]").forEach(function (el) {
      var files = {};
      list.forEach(function (b) {
        var r = b.checked ? rowOf(b) : null;
        var f = r ? r.getAttribute("data-file") : "";
        if (f) {
          files[f] = true;
        }
      });
      el.textContent = String(Object.keys(files).length);
    });
    form.querySelectorAll("[data-plan-est]").forEach(function (el) {
      var par = parseInt(el.getAttribute("data-parallel") || "1", 10) || 1;
      var per = parseInt(el.getAttribute("data-per-device") || "60", 10) || 60;
      el.textContent =
        n === 0
          ? "\u2013"
          : Math.round((Math.ceil(n / par) * per) / 60) + " min";
    });
    form.querySelectorAll("[data-plan-backup]").forEach(function (el) {
      var box = form.querySelector('input[name="backup"]');
      el.hidden = !!box && !box.checked;
    });
    // push where possible uploads to ESP32 only: say which selected devices download instead
    form.querySelectorAll("[data-push-hint]").forEach(function (el) {
      var sel = form.querySelector('select[name="delivery"]');
      var bad = 0;
      if (sel && sel.value === "push") {
        list.forEach(function (b) {
          var r = b.checked ? rowOf(b) : null;
          var f = r ? r.getAttribute("data-family") : "esp32";
          if (!f || f === "esp8266") {
            bad++;
          }
        });
      }
      el.hidden = bad === 0;
      el.textContent = msg.pushHint(bad);
    });
    // An image fits one chip family (#897, C3): the card of an image for another chip than a checked device, or for any
    // chip while a checked device's chip is unknown, cannot be chosen. A card switched off here is unchecked, and no other
    // card is checked in its place (C11). Plain equality with the row's family; the server's refusal stays the rule.
    var fams = {};
    list.forEach(function (b) {
      var r = b.checked ? rowOf(b) : null;
      if (r) {
        fams[r.getAttribute("data-family") || ""] = true;
      }
    });
    var imgOff = 0;
    form.querySelectorAll("[data-image-family]").forEach(function (card) {
      var input = card.querySelector('input[type="radio"]');
      if (!input) {
        return;
      }
      var fam = card.getAttribute("data-image-family");
      var bad = Object.keys(fams).some(function (f) {
        return f !== fam;
      });
      input.disabled = bad;
      if (bad) {
        input.checked = false;
        input.setAttribute("aria-describedby", "img-hint");
        imgOff++;
      } else {
        input.removeAttribute("aria-describedby");
      }
    });
    form.querySelectorAll("[data-image-hint]").forEach(function (el) {
      el.hidden = imgOff === 0;
      var said = imgOff === 0 ? "" : MSG.imageChip;
      if (el.textContent !== said) {
        el.textContent = said; // a status region: an equal text is not written again
      }
    });
    // buttons that act on the selection stay off until something is selected
    form.querySelectorAll("[data-needs-selection]").forEach(function (b) {
      b.disabled = n === 0;
      b.title = n === 0 ? "Select devices first" : "";
    });
    // the bulk action bar shows as soon as something is selected
    form.querySelectorAll("[data-bulkbar]").forEach(function (b) {
      b.hidden = n === 0;
    });
    // Actions that need a live device: the server skips selected devices that do not answer (the
    // scope page lists them). Say how many here, and switch the actions off when none answers.
    var down = list.filter(function (b) {
      return b.checked && !answers(rowOf(b));
    }).length;
    form.querySelectorAll("[data-bar-note]").forEach(function (c) {
      c.hidden = down === 0;
      c.textContent = msg.barNote(down, n);
    });
    form
      .querySelectorAll("[data-bulkbar] [data-needs-device]")
      .forEach(function (b) {
        var none = n > 0 && down === n;
        b.disabled = none;
        // the reason is the visible note of the bar, not a tooltip (a button like "Send command"
        // is self-explanatory and takes none)
        if (none) {
          b.setAttribute("aria-describedby", "bulk-note");
        } else {
          b.removeAttribute("aria-describedby");
        }
      });
    // an action on exactly two rows (compare two backups) shows only then. A ticked box that carries
    // data-no-compare (a backup that cannot be compared, the reason as its value) keeps the action in sight
    // for one or two ticked rows but switches it off, and the bar's note says why; the box itself stays
    // enabled, because the same boxes feed Delete selected. A hidden button is disabled as well: Enter in a
    // form control submits through the first submit button, and a hidden one still would.
    form.querySelectorAll("[data-needs-pair]").forEach(function (b) {
      var why = [];
      list.forEach(function (x) {
        var w = x.checked ? x.getAttribute("data-no-compare") : null;
        if (w && why.indexOf(w) < 0) {
          why.push(w);
        }
      });
      var blocked = why.length > 0 && n <= 2;
      b.hidden = !(n === 2 || blocked);
      b.disabled = b.hidden || blocked;
      if (blocked) {
        b.setAttribute("aria-describedby", "bk-compare-note");
      } else {
        b.removeAttribute("aria-describedby");
      }
      form.querySelectorAll("[data-pair-note]").forEach(function (note) {
        note.hidden = !blocked;
        note.textContent = blocked ? why.join("; ") : "";
      });
    });
  }
  // answers says whether the device of a row answers now (the health badge carries its state);
  // a row without a badge is assumed to.
  function answers(row) {
    var s = row && row.querySelector("[data-state]");
    var st = s ? s.getAttribute("data-state") : "online";
    return st === "online" || st === "stale";
  }
  // The row menus of the device list: Back up and Restart need a live device.
  // root is the document, or the one row whose badge a swap replaced (#1059). Only an element inside a row is judged
  // by its row's badge: a data-needs-device button elsewhere (Refresh identity on the device page) is marked blocked
  // by the page and by live.js, with its reason as text, and must keep that mark (#1072).
  function markDown(root) {
    root.querySelectorAll("[data-needs-device]").forEach(function (el) {
      var row = el.closest("tr, li.dcard");
      if (row && !el.closest("[data-bulkbar]")) {
        if (!answers(row)) {
          el.setAttribute("aria-disabled", "true");
          el.setAttribute("tabindex", "-1");
        } else {
          el.removeAttribute("aria-disabled");
          el.removeAttribute("tabindex");
        }
        // the reason is the row's own status badge beside the menu, not a tooltip
      }
    });
  }
  document.addEventListener(
    "click",
    function (e) {
      var t = e.target instanceof Element ? e.target : null;
      if (t && t.closest('[data-needs-device][aria-disabled="true"]')) {
        e.preventDefault();
        e.stopPropagation();
      }
    },
    true,
  );
  function syncAll() {
    markDown(document);
    document.querySelectorAll("[data-select-filter]").forEach(function (input) {
      input.hidden = false; // only useful with this script
      applyFilter(input);
    });
    document.querySelectorAll("[data-plan-devices]").forEach(function (p) {
      var f = picker(p);
      if (f) {
        sync(f);
      }
    });
    // the Backups tab has no select-all: the boxes the browser restores after Back or a reload still set its bar
    document.querySelectorAll("[data-needs-pair]").forEach(function (p) {
      var f = picker(p);
      if (f) {
        sync(f);
      }
    });
    // a kept selection with no table (the filter matches nothing): the set outlives the rows, and so must its bar (#1198)
    document.querySelectorAll("[data-select-keep]").forEach(function (s) {
      sync(s);
    });
    document.querySelectorAll("[data-select-all]").forEach(function (a) {
      a.hidden = false; // only useful with this script
      var row = a.closest("[data-select-all-row]");
      if (row) {
        row.hidden = false;
      }
      var f = picker(a);
      if (f) {
        sync(f);
      }
    });
  }
  // rowOf is the row of a box: a table row, or the label of a picker list
  function rowOf(b) {
    return b.closest("tr") || b.closest("[data-family]");
  }
  // wants says whether the quick selector picks the row.
  function wants(mode, row) {
    if (mode === "all") {
      return true;
    }
    if (mode === "none") {
      return false;
    }
    if (mode === "unused") {
      return !!row && row.getAttribute("data-unused") === "1";
    }
    if (mode === "update") {
      return !!row && row.getAttribute("data-update") === "1";
    }
    if (mode.indexOf("family:") === 0) {
      return !!row && row.getAttribute("data-family") === mode.slice(7);
    }
    return false;
  }

  document.addEventListener("change", function (e) {
    var t = e.target;
    if (
      (t instanceof HTMLSelectElement && t.name === "delivery") ||
      (t instanceof HTMLInputElement && t.name === "backup")
    ) {
      var df = picker(t);
      if (df) {
        sync(df);
      }
      return;
    }
    if (!(t instanceof HTMLInputElement)) {
      return;
    }
    var form = picker(t);
    if (!form) {
      return;
    }
    if (t.hasAttribute("data-select-all")) {
      setAll(form, t.checked);
    } else if (t.name === "id" || t.name === "device") {
      twin(form, t);
    }
    if (
      t.hasAttribute("data-select-all") ||
      t.name === "id" ||
      t.name === "device"
    ) {
      var kept1 = keepState(form);
      if (kept1) {
        keepFromPage(form, kept1);
      }
      sync(form);
    }
  });

  // "Select all N filtered" and Clear of a keeping scope, and the submit that ends its selection: the ids of the set that
  // are not on this page go with the form as hidden inputs, then the set is empty (a way back to the page shows no ticks).
  document.addEventListener("click", function (e) {
    var btn =
      e.target instanceof Element
        ? e.target.closest("[data-select-filtered], [data-select-clear]")
        : null;
    var scope = btn && btn.closest("[data-select-keep]");
    var k = keepState(scope);
    if (!k) {
      return;
    }
    if (btn.hasAttribute("data-select-clear")) {
      k.set.clear();
    } else {
      k.filtered.forEach(function (id) {
        k.set.add(id);
      });
    }
    keepSave(k);
    keepApply(scope, k);
    sync(scope);
  });
  document.addEventListener("submit", function (e) {
    var f = e.target;
    // getAttribute: a form's id property is its control named "id" (the boxes) when it has one
    var fid = f instanceof HTMLFormElement ? f.getAttribute("id") : null;
    if (!fid) {
      return;
    }
    document.querySelectorAll("[data-select-keep]").forEach(function (scope) {
      var k = scope.getAttribute("data-select-keep") === fid ? keepState(scope) : null;
      if (!k) {
        return;
      }
      f.querySelectorAll("input[data-keep-hidden]").forEach(function (i) {
        i.remove();
      });
      var onPage = {};
      allBoxes(scope).forEach(function (b) {
        onPage[b.value] = true;
      });
      k.set.forEach(function (id) {
        if (!onPage[id]) {
          var i = document.createElement("input");
          i.type = "hidden";
          i.name = "id";
          i.value = id;
          i.setAttribute("data-keep-hidden", "");
          f.appendChild(i);
        }
      });
      k.set.clear();
      keepSave(k);
    });
  });

  // Enter in a box of the Backups tab submits the form through its first enabled submit button, and once Compare is
  // off that is Delete selected: a keypress would open its confirmation. A pair is sent by pressing Compare.
  document.addEventListener("keydown", function (e) {
    var t = e.target;
    if (e.key === "Enter" && t instanceof HTMLInputElement && t.type === "checkbox") {
      var f = t.closest("form");
      if (f && f.querySelector("[data-needs-pair]")) {
        e.preventDefault();
      }
    }
  });

  // [data-select-filter]: a text input above a list of picker rows (#1146). It hides each row whose text (name, chip,
  // version and the reason a row is disabled) lacks one of the typed words, by setting hidden on the row. The input
  // itself carries hidden in the markup and is shown here: without this script it does nothing, and every row stays
  // shown. Enter must not submit the form (the first submit button would start the next step).
  function applyFilter(input) {
    var form = picker(input);
    if (!form) {
      return;
    }
    var words = input.value.toLowerCase().split(/\s+/).filter(Boolean);
    form.querySelectorAll("[data-family]").forEach(function (row) {
      var text = (row.textContent || "").toLowerCase();
      row.hidden = !words.every(function (w) {
        return text.indexOf(w) >= 0;
      });
    });
    sync(form);
  }
  document.addEventListener("input", function (e) {
    var t = e.target;
    if (t instanceof HTMLInputElement && t.hasAttribute("data-select-filter")) {
      applyFilter(t);
    }
  });
  document.addEventListener("keydown", function (e) {
    var t = e.target;
    if (
      e.key === "Enter" &&
      t instanceof HTMLInputElement &&
      t.hasAttribute("data-select-filter")
    ) {
      e.preventDefault();
    }
  });

  document.addEventListener("click", function (e) {
    var btn =
      e.target instanceof Element ? e.target.closest("[data-pick]") : null;
    if (!btn) {
      return;
    }
    var form = picker(btn);
    if (!form) {
      return;
    }
    e.preventDefault(); // handled here; without the script the submit button does it on the server
    var menu = btn.closest("details");
    if (menu) {
      menu.open = false; // a quick selection menu closes once it has picked
    }
    var mode = btn.getAttribute("data-pick");
    boxes(form).forEach(function (b) {
      if (shown(b)) {
        b.checked = wants(mode, rowOf(b));
        twin(form, b);
      }
    });
    sync(form);
  });

  document.addEventListener("DOMContentLoaded", syncAll);
  // the browser restores checkbox states after back/forward, without a change event; a page that comes back from the
  // back/forward cache reads its keeping selection again (it ended with the submit that left)
  window.addEventListener("pageshow", function (e) {
    if (e.persisted) {
      document.querySelectorAll("[data-select-keep]").forEach(function (scope) {
        keeps.delete(scope);
      });
    }
  });
  window.addEventListener("pageshow", syncAll);

  // What syncAll and sync read or write: the controls, the boxes and the outputs of a selection. A swap that
  // is, holds or sits inside none of them has nothing for syncAll to do, and the live cells of the device list
  // (about 90 swaps a second on 60 devices) are such swaps: the one thing in them that syncAll reads is the
  // health badge, which only touches its own row (below). The list reload and the scan results hold boxes.
  var SELECTION =
    '[data-select-all], [data-plan-devices], [data-needs-device], [data-bulkbar], [data-bar-note], [data-needs-selection], [data-select-suffix], [data-select-n], [data-needs-pair], [data-bar-count], [data-bar-label], [data-select-total], input[type="checkbox"][name="id"], input[type="checkbox"][name="device"]';
  function within(t, sel) {
    return t.matches(sel) || !!t.querySelector(sel);
  }
  document.addEventListener("htmx:afterSettle", function (e) {
    var t = e.target;
    if (!(t instanceof Element)) {
      return;
    }
    if (within(t, SELECTION) || t.closest("[data-select-keep]")) {
      syncAll(); // cross-region by nature: the bulk bar counts every ticked row; a kept selection outlives its rows
    } else if (t.closest("[data-state]") || t.querySelector("[data-state]")) {
      // a health cell: the row menu (Back up now, Restart) and the bar note follow the badge of this row
      var row = t.closest("tr, li.dcard");
      var box = row && row.querySelector('input[name="id"]:checked, input[name="device"]:checked');
      if (row) {
        markDown(row);
      }
      var f = box && picker(box);
      if (f) {
        sync(f);
      }
    }
  });

  // The device list (#devtable) and the Devices card of the Backups page (#950) reload themselves on
  // server events: both are a [data-live-region] whose own insides htmx swaps. A reload would close the
  // row menu or dialog the user is in, so it waits until they are done. A selection alone does not
  // block it: the checked ids are put back after the swap (rows that are gone drop out) and the
  // htmx:afterSettle handler above recomputes the bulk bar.
  var deferred = new Set(); // regions whose reload was held back
  var kept = new WeakMap(); // region -> the ids that were ticked when its reload arrived
  function region(t) {
    return t instanceof Element && t.hasAttribute("data-live-region");
  }
  // open says whether the reader is in the middle of something the reload would close: a menu or a
  // fold in the region, in what the same reload replaces out of band (hx-select-oob: the Storage
  // fold of the Backups page), or any dialog.
  function open(t) {
    if (t.querySelector("details[open]") || document.querySelector("dialog[open]:not([data-static])")) {
      return true;
    }
    return (t.getAttribute("hx-select-oob") || "")
      .split(",")
      .some(function (spec) {
        var el = document.getElementById(spec.split(":")[0].trim().replace(/^#/, ""));
        return !!el && !!el.querySelector("details[open]");
      });
  }
  // A power toggle and a reload of the list race (#463): a reload that was rendered before the
  // toggle finished carries the old relay state, and applying it after the toggle's answer puts
  // that state back (the answer and the live events only swap the cell they were sent to, which
  // the reload has replaced). Nothing corrects it before the next poll. So a reload is applied
  // only if no toggle was running at any moment since it was sent; otherwise it is dropped and
  // asked for again, which renders after the toggle. ticks orders the requests without clocks.
  var ticks = 0;
  var sentAt = new WeakMap(); // reload xhr -> tick at which it was sent
  var toggling = 0; // toggles sent and not finished
  var lastToggleEnd = 0; // tick at which the latest toggle finished
  function staleReload(xhr) {
    var sent = xhr && sentAt.get(xhr);
    return sent !== undefined && (toggling > 0 || lastToggleEnd > sent);
  }
  document.addEventListener("htmx:beforeSend", function (e) {
    var d = e.detail || {};
    var el = d.elt;
    if (!d.xhr || !el) {
      return;
    }
    ticks++;
    if (region(el)) {
      sentAt.set(d.xhr, ticks);
    } else if (el.classList && el.classList.contains("pwr")) {
      toggling++;
      // loadend follows the swap, for load, error, abort and timeout alike
      d.xhr.addEventListener("loadend", function () {
        toggling--;
        lastToggleEnd = ++ticks;
        flush();
      });
    }
  });
  function flush() {
    if (toggling > 0) {
      return;
    }
    deferred.forEach(function (t) {
      if (!t.isConnected) {
        deferred.delete(t); // the page replaced it
      } else if (!open(t)) {
        deferred.delete(t);
        // the region's own trigger (sse:resync) sends the request: htmx:beforeSend then names the
        // region as its source, so staleReload can tell this request from any other
        if (window.htmx) {
          window.htmx.trigger(t, "sse:resync");
        }
      }
    });
  }
  document.addEventListener("htmx:beforeSwap", function (e) {
    var t = e.detail && e.detail.target;
    if (!region(t)) {
      return;
    }
    if (open(t) || staleReload(e.detail.xhr)) {
      e.detail.shouldSwap = false;
      deferred.add(t);
      // a stale reload has nothing to wait for once the toggle is over: ask again at once (an
      // open menu or a running toggle calls flush itself when it ends)
      Promise.resolve().then(flush);
      return;
    }
    kept.set(
      t,
      Array.prototype.map.call(
        t.querySelectorAll('input[name="id"]:checked'),
        function (b) {
          return b.value;
        },
      ),
    );
  });
  document.addEventListener("htmx:afterSwap", function (e) {
    var t = e.detail && e.detail.target;
    if (!region(t) || !kept.has(t)) {
      return;
    }
    var ids = kept.get(t);
    kept.delete(t);
    t.querySelectorAll('input[name="id"]').forEach(function (b) {
      b.checked = ids.indexOf(b.value) >= 0;
    });
    var scope = t.closest("[data-select-keep]");
    var k = scope && keepState(scope); // the swap brought new id lists: a device that is gone drops out
    if (k) {
      keepApply(scope, k);
    }
  });
  // The network scan streams its results into #scan-live while the reader ticks rows (#144): the
  // ticked ids are put back after each swap, and htmx:afterSettle recomputes the bulk bar. The last
  // event replaces the whole #scan (outerHTML): its old element is detached after the swap and its
  // htmx:sseMessage no longer reaches the document, so htmx:afterSwap of the new one restores as well.
  var keptScan = null;
  function restoreScan() {
    var live = document.getElementById("scan-live");
    if (!keptScan || !live) {
      return;
    }
    var ids = keptScan;
    keptScan = null;
    live.querySelectorAll('input[name="id"]').forEach(function (b) {
      b.checked = ids.indexOf(b.value) >= 0;
    });
  }
  document.addEventListener("htmx:sseBeforeMessage", function (e) {
    var t = e.target;
    if (!t || (t.id !== "scan-live" && t.id !== "scan")) {
      return;
    }
    var live = document.getElementById("scan-live");
    keptScan = live
      ? Array.prototype.map.call(
          live.querySelectorAll('input[name="id"]:checked'),
          function (b) {
            return b.value;
          },
        )
      : null;
  });
  document.addEventListener("htmx:sseMessage", restoreScan);
  document.addEventListener("htmx:afterSwap", restoreScan);
  // The server's HTML has the select-all controls hidden and the bulk bar's count empty; syncAll shows
  // and fills them. Run it as soon as the content is in, after the restore of the ticked rows above (the
  // count follows the ticks), not only at afterSettle: the controls blinked on every list refresh (#594).
  // Only for the swaps that bring those controls (the list and the scan results): syncAll walks the whole
  // document, and the live cells of a 60-device list swap about 90 times a second (#726); the afterSettle
  // handler above gives those the one thing they change for it, the health badge of their row (#1059).
  document.addEventListener("htmx:afterSwap", function (e) {
    var t = e.target;
    if (t instanceof Element && (region(t) || t.id === "scan" || t.id === "scan-live")) {
      syncAll();
    }
  });
  // toggle and close do not bubble: listen in the capture phase; wait a tick for the state to settle
  ["toggle", "close"].forEach(function (n) {
    document.addEventListener(
      n,
      function () {
        setTimeout(flush, 0);
      },
      true,
    );
  });
})();
