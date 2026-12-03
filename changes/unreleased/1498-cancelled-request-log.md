---
section: Fixed
user: A page you left while it loaded no longer puts a warning in the log.
---
Logs: a page request the browser abandoned (navigation, closed tab) no longer logs "context canceled" as a WARN, such as "stability: reading restarts"; it is a debug line. Timeouts and other read errors stay warnings (#1498). Starting an update no longer loses the audit entry for an uploaded firmware, or the remembered ESP32-S2 build, when the browser leaves right after Start
