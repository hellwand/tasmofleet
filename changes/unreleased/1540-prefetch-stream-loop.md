---
section: Fixed
user: The prefetch progress page no longer reconnects its live stream on every update
---
The progress card of a firmware prefetch opened a new event stream with every update (measured: 234 connections in 5 seconds), because the card that holds the connection also replaced itself with each message. Every connection took one of the open-stream slots and re-rendered the card, so a click on it could be lost and a busy page could be refused with "too many open event streams". The connection now sits on the card, which is replaced only when the run ends; the progress inside it updates in place over one stream, and the run's data, the card text and its look are unchanged (#1540)
