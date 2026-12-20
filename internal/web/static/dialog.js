// Opens the dialogs of links and buttons with data-dialog (changelogs, delete
// confirmations). Without this file such a link goes to its page: the release
// shown inline, or the confirmation page of the action.
(function () {
  "use strict";
  // A dialog shared by many rows (the device list) is filled from the data-dlg-*
  // attributes of the link that opens it: title, text, the form's action and the
  // confirming button's verb; data-dlg-danger makes that button danger-solid (and its absence
  // puts it back to primary, so a red verb never carries over to the next opener);
  // data-dlg-dismiss names the dismissing button when "Cancel" would be ambiguous ("Keep
  // running"); data-dlg-field-<name> fills the hidden input[data-fill-field="<name>"] (the rule
  // a shared delete dialog removes), and an opener without it empties the field.
  // data-fill-opt="<name>" marks an option of the dialog (a checkbox with its label); it is shown, and
  // its input enabled, only when the opener has data-dlg-opt-<name>: a hidden option never posts, so the
  // Restart of a row cannot carry the "Also delete its backups" of a Delete.
  function fill(dlg, opener) {
    // A box marked data-dlg-reset starts unticked on every open, in a dialog drawn for one device
    // as well as in the shared one: a tick made for one device never carries over to the next
    // opening (the box deletes things that cannot be brought back).
    dlg.querySelectorAll("input[data-dlg-reset]").forEach(function (el) {
      el.checked = false;
    });
    if (!opener.hasAttribute("data-dlg-title")) {
      return;
    }
    var set = function (name, fn) {
      dlg.querySelectorAll('[data-fill="' + name + '"]').forEach(fn);
    };
    set("title", function (el) {
      el.textContent = opener.getAttribute("data-dlg-title");
    });
    set("text", function (el) {
      var text = opener.getAttribute("data-dlg-text") || "";
      // data-dlg-at (RFC 3339) and data-dlg-ts (format key) name a time written into the text
      // in the server's zone; time.js says the same instant in the browser's zone
      var at = opener.getAttribute("data-dlg-at");
      var shown = opener.getAttribute("data-dlg-shown");
      if (at && shown && window.tasmofleetFormatTime) {
        var local = window.tasmofleetFormatTime(at, opener.getAttribute("data-dlg-ts"));
        if (local) text = text.split(shown).join(local);
      }
      el.textContent = text;
    });
    set("form", function (el) {
      el.setAttribute("action", opener.getAttribute("data-dlg-action") || "");
    });
    set("dismiss", function (el) {
      el.textContent = opener.getAttribute("data-dlg-dismiss") || "Cancel";
    });
    set("verb", function (el) {
      var danger = opener.hasAttribute("data-dlg-danger");
      el.textContent = opener.getAttribute("data-dlg-verb") || "";
      el.classList.toggle("btn-danger-solid", danger);
      el.classList.toggle("btn-primary", !danger);
    });
    dlg.querySelectorAll("[data-fill-opt]").forEach(function (el) {
      var on = opener.hasAttribute("data-dlg-opt-" + el.getAttribute("data-fill-opt"));
      el.hidden = !on;
      el.querySelectorAll("input").forEach(function (input) {
        input.disabled = !on;
      });
    });
    dlg.querySelectorAll("input[data-fill-field]").forEach(function (el) {
      el.value = opener.getAttribute("data-dlg-field-" + el.getAttribute("data-fill-field")) || "";
    });
  }
  // A dialog whose confirming button is danger-solid opens on its Cancel (the first element with
  // data-close), not on the first focusable thing in it (the Copy button of a file's checksum):
  // Enter or Space on a dialog that just opened must not run the destructive action.
  function focusCancel(dlg) {
    if (!dlg.querySelector('button[type="submit"].btn-danger-solid')) {
      return;
    }
    var cancel = dlg.querySelector("[data-close]");
    if (cancel) {
      cancel.focus();
    }
  }
  document.addEventListener("click", function (e) {
    var t = e.target instanceof Element ? e.target : null;
    if (!t) {
      return;
    }
    var opener = t.closest("[data-dialog]");
    if (opener) {
      var dlg = document.getElementById(opener.getAttribute("data-dialog"));
      if (dlg && typeof dlg.showModal === "function") {
        e.preventDefault();
        // The menu the trigger sat in (a row menu, the user menu) must not stay open
        // behind the modal; the style guide's static menus stay as they are.
        document
          .querySelectorAll(
            "details.rowmenu[open]:not([data-static]), details.navgroup[open]:not([data-static])",
          )
          .forEach(function (m) {
            m.open = false;
          });
        fill(dlg, opener);
        dlg.showModal();
        focusCancel(dlg);
      }
      return;
    }
    if (t.closest("[data-close]")) {
      var d = t.closest("dialog");
      if (d) {
        d.close();
      }
      return;
    }
    if (t instanceof HTMLDialogElement && t.open) {
      t.close();
    } // click on the backdrop
  });
  // The bulk bar's dialog (#1145). Restart and Power on / off of the bar post to the server with hx-post and
  // hx-target="#dlg-bulk"; the answer is the dialog itself, built by the server (it alone knows who is skipped and
  // holds the restart's token), and replaces the placeholder. A swapped-in dialog[data-autoopen] opens as a modal
  // here, and closing it returns the focus to the button that asked (the swap leaves the browser no opener to
  // restore). An answer that is not a 2xx (a refused post, a lost session, a server error) is not drawn into the
  // dialog: the button is pressed the way it works without this script, so the person sees that page.
  var bulkOpener = null;
  function pressNatively(btn) {
    if (btn && btn.form && typeof btn.form.requestSubmit === "function") {
      // form.js keeps the button disabled until htmx:afterRequest, which comes after htmx:beforeSwap; a disabled
      // submitter is sent without its name and value, so the server would not know which step was asked for
      btn.disabled = false;
      btn.form.requestSubmit(btn); // the button's own formaction, name and value; it does not click again
    }
  }
  document.addEventListener("htmx:beforeRequest", function (e) {
    var el = e.detail && e.detail.elt;
    if (el && el.getAttribute && el.getAttribute("hx-target") === "#dlg-bulk") {
      bulkOpener = el;
    }
  });
  document.addEventListener("htmx:beforeSwap", function (e) {
    var d = e.detail;
    if (!d || !d.target || d.target.id !== "dlg-bulk" || !d.xhr) {
      return;
    }
    if (d.xhr.status < 200 || d.xhr.status > 299) {
      d.shouldSwap = false;
      pressNatively(d.requestConfig && d.requestConfig.elt);
    }
  });
  document.addEventListener("htmx:sendError", function (e) {
    var d = e.detail;
    if (d && d.target && d.target.id === "dlg-bulk") {
      pressNatively(d.requestConfig && d.requestConfig.elt);
    }
  });
  // A server-sent dialog opens once: data-autoopen is removed as it opens, so a dialog the person closed
  // (Cancel, Escape) stays closed through the swaps that follow (the device list swaps cells many times a second).
  // Only the swap that targets #dlg-bulk can bring one (the device list's live cells swap about 90 times a second
  // and must not make this listener query the whole document, #726, #1059).
  document.addEventListener("htmx:afterSwap", function (e) {
    var t = e.detail && e.detail.target;
    if (!t || t.id !== "dlg-bulk") {
      return;
    }
    var d = document.getElementById("dlg-bulk");
    if (!d || !d.matches("[data-autoopen]:not([open])")) {
      return;
    }
    if (typeof d.showModal !== "function") {
      return;
    }
    d.removeAttribute("data-autoopen");
    d.showModal();
    focusCancel(d);
    d.addEventListener(
      "close",
      function () {
        if (bulkOpener && bulkOpener.isConnected) {
          bulkOpener.focus();
        }
      },
      { once: true },
    );
  });
  // A dialog the server sends open (data-autoopen: the answer to a refused action, such as
  // "Confirm it's you") becomes a modal: focus inside, the page behind it inert. Without this
  // file it stays open in the page.
  document
    .querySelectorAll("dialog[data-autoopen][open]")
    .forEach(function (d) {
      if (typeof d.showModal === "function") {
        d.removeAttribute("data-autoopen"); // opened once: a closed step-up dialog is not reopened by a later swap
        d.close();
        d.showModal();
        focusCancel(d);
      }
    });
})();
