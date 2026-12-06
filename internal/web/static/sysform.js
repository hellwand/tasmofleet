// The Settings page (System -> Settings). All six tabs are in one form; this file
//  - shows one tab at a time without a page load, so edits on another tab are not lost,
//  - tracks unsaved changes per tab (save bar, dot and a hidden "Unsaved changes" in the tab strip, leave warning),
//  - marks settings and cards whose switch or sign-in mode is off (data-depends) is-off and inert; the controls inside
//    take the disabled look from app.css, the text keeps its colour (#1071),
//  - runs the phone section picker.
// Without this file the tabs are links (a page load per tab); a card that does not apply for the configured sign-in
// mode is still drawn inactive by the server, the other dependent settings are enabled.
(function () {
  "use strict";

  var form = document.getElementById("sysform");
  if (!form) {
    return;
  }
  var strip = document.querySelector(
    'nav.utabs[aria-label="Settings sections"]',
  );
  var picker = document.querySelector("[data-sys-picker]");
  var bar = form.querySelector("[data-sys-bar]");
  var leaving = false; // Save and Discard must not trigger the leave warning

  function panels() {
    return Array.prototype.slice.call(form.querySelectorAll("[data-sys-tab]"));
  }
  function slugOfHref(href) {
    var m = /[?&]tab=([a-z]+)/.exec(href || "");
    return m ? m[1] : "";
  }

  // ---- tabs ----
  function showTab(slug) {
    var known = false;
    document.querySelectorAll("[data-sys-tab]").forEach(function (el) {
      var on = el.getAttribute("data-sys-tab") === slug;
      known = known || on;
      el.hidden = !on;
    });
    if (!known) {
      return false;
    }
    if (strip) {
      strip.querySelectorAll("a.utab").forEach(function (a) {
        if (slugOfHref(a.getAttribute("href")) === slug) {
          a.setAttribute("aria-current", "page");
        } else {
          a.removeAttribute("aria-current");
        }
      });
    }
    if (picker) {
      picker.querySelector("select").value = slug;
    }
    // Save returns to the tab that was open, and Discard reloads it.
    form.setAttribute(
      "action",
      form.getAttribute("action").replace(/tab=[a-z]*/, "tab=" + slug),
    );
    var discard = bar && bar.querySelector("a.btn");
    if (discard) {
      discard.setAttribute(
        "href",
        discard.getAttribute("href").replace(/tab=[a-z]*/, "tab=" + slug),
      );
    }
    try {
      history.replaceState(null, "", "?tab=" + slug);
    } catch (e) {
      /* a sandboxed frame: the address stays */
    }
    return true;
  }
  if (strip) {
    strip.addEventListener("click", function (e) {
      var a = e.target instanceof Element ? e.target.closest("a.utab") : null;
      if (!a || e.ctrlKey || e.metaKey || e.shiftKey || e.button !== 0) {
        return;
      }
      if (showTab(slugOfHref(a.getAttribute("href")))) {
        e.preventDefault();
      }
    });
  }
  if (picker) {
    picker.hidden = false; // the phone CSS then hides the strip
    picker.querySelector("select").addEventListener("change", function (e) {
      showTab(e.target.value);
    });
  }

  // A link inside a tab to another tab (the network scan card names the device networks) switches
  // the tab without a page load, so unsaved edits stay.
  form.addEventListener("click", function (e) {
    var a = e.target instanceof Element ? e.target.closest("a[data-sys-goto]") : null;
    if (!a || e.ctrlKey || e.metaKey || e.shiftKey || e.button !== 0) {
      return;
    }
    if (showTab(a.getAttribute("data-sys-goto"))) {
      e.preventDefault();
      var card = document.getElementById("card-networks");
      if (card) {
        card.scrollIntoView();
      }
    }
  });

  // ---- broker or CA changed: keep the stored password ----
  // The option only matters while host or port differ from the stored value (defaultValue), or the CA certificate
  // differs from the saved text (data-sys-stored of the CA field): a new trust anchor changes which server can pass as
  // the broker (#856). The words say which of the two changed; the reason under the option shows for a CA change.
  var keep = form.querySelector("[data-broker-keep]");
  var keepWhy = keep && keep.nextElementSibling;
  if (keepWhy && !keepWhy.hasAttribute("data-keep-why")) {
    keepWhy = null;
  }
  function brokerKeep() {
    if (!keep) {
      return;
    }
    var host = form.elements["mqtt.host"];
    var port = form.elements["mqtt.port"];
    var box = keep.querySelector("input");
    var ca = form.elements["v.MQTT_CA"];
    var caWrap = ca && ca.closest("[data-sys-stored]");
    // Compare with the broker that is SAVED (data attributes), not with what the page loaded with:
    // after a refused save the page shows the new broker, and the server still wants the choice.
    var brokerChanged =
      (host && host.value !== keep.getAttribute("data-stored-host")) ||
      (port && port.value !== keep.getAttribute("data-stored-port"));
    var tls = form.elements["mqtt.tls"];
    // a CA does nothing for a plain tcp:// broker, so it asks nothing there
    var caChanged = !!(
      caWrap &&
      (!tls || tls.checked) &&
      ca.value !== caWrap.getAttribute("data-sys-stored")
    );
    var changed = brokerChanged || caChanged;
    if (box.defaultChecked) {
      changed = true; // ticked in the save that is shown again: never hide or untick it
    }
    keep.hidden = !changed;
    var forBroker = keep.querySelector("[data-keep-broker]");
    var forCA = keep.querySelector("[data-keep-ca]");
    if (forBroker && forCA) {
      forBroker.hidden = caChanged && !brokerChanged;
      forCA.hidden = !(caChanged && !brokerChanged);
    }
    if (keepWhy) {
      keepWhy.hidden = !(changed && caChanged);
      var tpl = keepWhy.getAttribute("data-template");
      if (tpl && host) {
        keepWhy.textContent = tpl.replace("{host}", host.value);
      }
    }
    if (!changed) {
      box.checked = false;
    }
  }

  // ---- unsaved changes ----
  function controls() {
    return Array.prototype.slice.call(form.elements).filter(function (c) {
      return (
        c.name &&
        c.name !== "csrf" &&
        c.type !== "hidden" &&
        c.type !== "submit" &&
        c.type !== "button"
      );
    });
  }
  function valueOf(c) {
    if (c.type === "checkbox" || c.type === "radio") {
      return c.checked ? "1" : "0";
    }
    return c.value;
  }
  var initial = new Map();
  controls().forEach(function (c) {
    initial.set(c, valueOf(c));
  });
  // What a field posts, as the server draws the stored value (data-sys-stored on the field's wrapper, sysStored in
  // sysconfig.go): a switch is "true" or "false", a group of boxes the ticked values joined with commas, a group of
  // radios the chosen one, anything else its value.
  function fieldValue(wrap, name) {
    var cs = controls().filter(function (c) {
      return c.name === name && wrap.contains(c);
    });
    if (cs.length === 0) {
      return null;
    }
    if (cs[0].type === "checkbox" && cs[0].getAttribute("role") === "switch") {
      return cs[0].checked ? "true" : "false";
    }
    if (cs[0].type === "checkbox") {
      return cs
        .filter(function (c) {
          return c.checked;
        })
        .map(function (c) {
          return c.value;
        })
        .join(",");
    }
    if (cs[0].type === "radio") {
      var on = cs.filter(function (c) {
        return c.checked;
      })[0];
      return on ? on.value : "";
    }
    return cs[0].value;
  }
  // A control is unsaved when it differs from what is STORED, not from what the page loaded with: after a refused
  // save the page draws the typed values, and taking them as the baseline made the bar read "No unsaved changes"
  // beside a rejected value (#1358). The server draws the stored value on the field (data-sys-stored) and on the
  // broker group; every other control (the reset boxes, the keep option, a secret, which is never drawn) keeps the
  // value it had when the page loaded.
  function changedControl(c) {
    var wrap = c.closest("[data-sys-stored]");
    if (wrap && c.name === "v." + wrap.getAttribute("data-key")) {
      var now = fieldValue(wrap, c.name);
      return now !== null && now !== wrap.getAttribute("data-sys-stored");
    }
    var broker = c.closest("[data-sys-stored-tls]");
    if (broker && c.name === "mqtt.host") {
      return c.value !== broker.getAttribute("data-sys-stored-host");
    }
    if (broker && c.name === "mqtt.port") {
      return c.value !== broker.getAttribute("data-sys-stored-port");
    }
    if (broker && c.name === "mqtt.tls") {
      return (
        (c.checked ? "1" : "0") !== broker.getAttribute("data-sys-stored-tls")
      );
    }
    return valueOf(c) !== initial.get(c);
  }
  function dirtyTabs() {
    var out = [];
    panels().forEach(function (p) {
      var changed = controls().some(function (c) {
        return p.contains(c) && changedControl(c);
      });
      if (changed) {
        out.push(p.getAttribute("data-sys-tab"));
      }
    });
    return out;
  }
  function tabLabel(slug) {
    var a = strip && strip.querySelector('a.utab[href*="tab=' + slug + '"]');
    if (!a) {
      return slug;
    }
    var name = a.cloneNode(true);
    name.querySelectorAll(".sr-only").forEach(function (s) {
      s.remove();
    });
    return name.textContent.trim();
  }
  function refresh() {
    var dirty = dirtyTabs();
    if (strip) {
      strip.querySelectorAll("a.utab").forEach(function (a) {
        var on = dirty.indexOf(slugOfHref(a.getAttribute("href"))) >= 0;
        a.classList.toggle("is-dirty", on);
        // the dot is colour only: a screen reader hears the same in words (#1113)
        var said = a.querySelector(".utab-unsaved");
        if (on && !said) {
          said = document.createElement("span");
          said.className = "sr-only utab-unsaved";
          said.textContent = " Unsaved changes";
          a.appendChild(said);
        } else if (!on && said) {
          said.remove();
        }
      });
    }
    if (!bar) {
      return;
    }
    bar.classList.toggle("is-dirty", dirty.length > 0);
    if (bar.hasAttribute("data-sbar-auto")) {
      // no bar while nothing is changed, on every page with a save bar (#949, #990): a sticky bar that
      // stays on screen covers what scrolls behind it.
      // Shown before the text below changes, so a screen reader hears the new state.
      bar.hidden = dirty.length === 0;
    }
    // the chips name tabs: a page without a tab row (Devices > Backups, System > TasmoFleet backup) is one
    // section, so it gets no chip and no colon announcing one (#1113)
    bar.querySelector("[data-sbar-state]").textContent = !dirty.length
      ? "No unsaved changes"
      : strip
        ? "Unsaved changes:"
        : "Unsaved changes";
    var chips = bar.querySelector("[data-sbar-chips]");
    chips.textContent = "";
    if (strip) {
      dirty.forEach(function (slug) {
        var chip = document.createElement("span");
        chip.className = "sbar-chip";
        chip.textContent = tabLabel(slug);
        chips.appendChild(chip);
      });
    }
    if (picker) {
      Array.prototype.forEach.call(
        picker.querySelectorAll("option"),
        function (o) {
          var base = o.textContent.replace(/ •$/, "");
          o.textContent = dirty.indexOf(o.value) >= 0 ? base + " •" : base;
        },
      );
    }
  }

  // ---- dependent settings ----
  // data-depends="NAME" (a switch is on), "NAME=value" (the setting has that value) or "NAME!=value" (it has another;
  // "NAME!=" is a field that is not empty). The value of a radio group is the checked one, the value of a select or a
  // text field is what it holds. The server draws a card whose control the page does not have (a setting the
  // environment fixes) off from the start (sysRuleOn in syscards.go reads the same rules: change both together);
  // this script keeps the state current while the control exists and leaves an element alone while it does not (null).
  function isOn(rule) {
    var m = /^(.*?)(!?=)(.*)$/.exec(rule);
    var name = m ? m[1] : rule;
    var ctl = Array.prototype.slice.call(form.elements).filter(function (c) {
      return c.name === name && c.type !== "hidden";
    });
    if (ctl.length === 0) {
      return null;
    }
    if (m) {
      var has = ctl.some(function (c) {
        if (c.type === "checkbox" || c.type === "radio") {
          return c.checked && c.value === m[3];
        }
        return c.value === m[3];
      });
      return m[2] === "=" ? has : !has;
    }
    return ctl.some(function (c) {
      return c.checked;
    });
  }
  function depends() {
    document.querySelectorAll("[data-depends]").forEach(function (el) {
      var on = isOn(el.getAttribute("data-depends"));
      if (on === null) {
        return;
      }
      el.classList.toggle("is-off", !on);
      if (on) {
        el.removeAttribute("inert");
      } else {
        el.setAttribute("inert", "");
      }
    });
  }

  function changed() {
    depends();
    brokerKeep();
    refresh();
  }
  form.addEventListener("input", changed);
  form.addEventListener("change", changed);
  form.addEventListener("submit", function () {
    leaving = true;
  });
  if (bar) {
    bar.addEventListener("click", function (e) {
      if (e.target instanceof Element && e.target.closest("a.btn")) {
        leaving = true; // Discard throws the edits away on purpose
      }
    });
  }
  window.addEventListener("beforeunload", function (e) {
    if (!leaving && dirtyTabs().length > 0) {
      e.preventDefault();
      e.returnValue = "";
    }
  });
  window.addEventListener("pageshow", function () {
    leaving = false;
  });

  depends();
  brokerKeep();
  refresh();
  document.addEventListener("DOMContentLoaded", function () {
    // form.js puts back typed values after a step-up; they count as unsaved changes
    depends();
    brokerKeep();
    refresh();
  });
})();
