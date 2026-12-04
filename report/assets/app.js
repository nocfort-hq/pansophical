// Copyright 2026 The Pansophical Authors
// SPDX-License-Identifier: Apache-2.0
// Filters for the timeline. Reads the rendered page only; the page works
// without this script.
(function () {
  "use strict";
  var controls = document.getElementById("controls");
  var rows = Array.prototype.slice.call(document.querySelectorAll("#rows > details.row"));
  if (!controls || rows.length === 0) { return; }
  controls.hidden = false;
  var q = document.getElementById("q");
  var kinds = Array.prototype.slice.call(document.querySelectorAll("input.kind"));
  var shown = document.getElementById("shown");
  var text = rows.map(function (r) { return r.textContent.toLowerCase(); });
  function apply() {
    var on = {};
    kinds.forEach(function (k) { on[k.value] = k.checked; });
    var needle = q.value.trim().toLowerCase();
    var n = 0;
    rows.forEach(function (r, i) {
      var ok = on[r.getAttribute("data-kind")] !== false && (needle === "" || text[i].indexOf(needle) >= 0);
      r.classList.toggle("hide", !ok);
      if (ok) { n++; }
    });
    shown.textContent = n + " of " + rows.length + " shown";
  }
  q.addEventListener("input", apply);
  kinds.forEach(function (k) { k.addEventListener("change", apply); });
  document.getElementById("expand").addEventListener("click", function () {
    rows.forEach(function (r) { if (!r.classList.contains("hide")) { r.open = true; } });
  });
  document.getElementById("collapse").addEventListener("click", function () {
    rows.forEach(function (r) { r.open = false; });
  });
  if (location.hash.length > 1) {
    var t = document.getElementById(location.hash.slice(1));
    if (t && t.tagName === "DETAILS") { t.open = true; }
  }
  window.addEventListener("hashchange", function () {
    var t = document.getElementById(location.hash.slice(1));
    if (t && t.tagName === "DETAILS") { t.open = true; }
  });
  apply();
})();
