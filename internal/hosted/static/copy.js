// /static/copy.js: the only script on the hosted pages (CSP script-src 'self').
// Unhides each copy button and copies the text of the element its data-copy names.
const live = document.getElementById("copy-status");
for (const btn of document.querySelectorAll("button[data-copy]")) {
  btn.hidden = false;
  btn.addEventListener("click", async () => {
    const text = document.getElementById(btn.dataset.copy)?.textContent ?? "";
    try { await navigator.clipboard.writeText(text.trim()); } catch { return; }
    btn.dataset.copied = "";
    if (live) live.textContent = "Copied";
    setTimeout(() => { delete btn.dataset.copied; if (live) live.textContent = ""; }, 2000);
  });
}
