import test from "node:test";
import assert from "node:assert/strict";
import { createRequire } from "node:module";

// The sentences of internal/web/static/select.js (#1513): the selection counts of the device list, the update
// picker, the Backups card and the push hint. Each count form is one whole sentence, so each test compares the full text.
const { msg } = createRequire(import.meta.url)("../internal/web/static/select.js");

// Why: the same line is also written by the server before the script runs (devices.templ); "1 devices selected" or
// "1 device selecteds" would show only after the first click, and a translation needs the sentence whole.
test("devices selected: one sentence per count form", () => {
  assert.equal(msg.devicesSelected(0), "0 devices selected");
  assert.equal(msg.devicesSelected(1), "1 device selected");
  assert.equal(msg.devicesSelected(25), "25 devices selected");
});

test("selection count of a list", () => {
  assert.equal(msg.selectedOf(3, 40), "3 of 40 selected");
});

// Why: rows the filter hides still post, so the count names them; with none hidden the line stays short.
test("selected: names the rows the filter hides only when there are some", () => {
  assert.equal(msg.selected(2, 0), "2 selected");
  assert.equal(msg.selected(3, 2), "3 selected (2 hidden by the filter)");
  assert.equal(msg.selected(0, 0), "0 selected");
});

// Why: push upload works for ESP32 only; the person must see how many of the selected devices download instead,
// and one device must not read "1 selected devices are".
test("push hint: one sentence per count form, nothing when no device is affected", () => {
  assert.equal(msg.pushHint(0), "");
  assert.equal(
    msg.pushHint(1),
    "Push upload is for ESP32 devices only. 1 selected device is an ESP8266 or of unknown type and downloads its file instead.",
  );
  assert.equal(
    msg.pushHint(4),
    "Push upload is for ESP32 devices only. 4 selected devices are ESP8266 or of unknown type and download their files instead.",
  );
});

// Why: the actions that need a live device skip the ones that do not answer; the bar says how many, and "none"
// only when every selected device is down. The note stands beside Edit…, which includes offline devices (#1621),
// so it names the device actions and does not claim that "they" are skipped.
test("bar note: how many selected devices the device actions skip", () => {
  assert.equal(msg.barNote(0, 3), "");
  assert.equal(msg.barNote(1, 1), "it is not online");
  assert.equal(msg.barNote(3, 3), "none of them is online");
  assert.equal(msg.barNote(1, 3), "1 offline: device actions skip it");
  assert.equal(msg.barNote(2, 3), "2 offline: device actions skip them");
});
