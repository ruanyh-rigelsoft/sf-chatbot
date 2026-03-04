// background.js — Service Worker (Manifest V3)
// Opens the Side Panel when the user clicks the extension icon.

chrome.sidePanel
  .setPanelBehavior({ openPanelOnActionClick: true })
  .catch((err) => console.error("sidePanel.setPanelBehavior:", err));
