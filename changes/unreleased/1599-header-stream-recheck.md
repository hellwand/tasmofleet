---
section: Security
---
Header mode (`TRUSTED_PROXIES`): an open live-update stream now ends at its re-check every 20 seconds and the browser reconnects through the proxy, which checks the user again, so a user the proxy no longer admits stops receiving live data within about 25 seconds instead of keeping it until the page reconnects; as with Home Assistant streams, each reconnect reloads the live parts of an open page. Such a planned end, here and for Home Assistant, now asks the browser to reconnect after a quarter of a second instead of 4 seconds; an in-tab browser notice published in that short gap is still lost to the tab, while Web Push, webhook and e-mail notifications are unaffected (#1599)
