// Loaded by the static frontend. It marks the asset bundle as executed, which a
// request through the public URL proves: HTML, CSS and JavaScript all arrive.
document.addEventListener("DOMContentLoaded", function () {
  var el = document.getElementById("loaded");
  if (el) {
    el.textContent = "assets loaded";
  }
});
