---
section: Changed
user: Restart and Power on or off from the device list ask in a dialog instead of a page of their own.
---
Restart, Power on and Power off of the bulk bar open a dialog on the list instead of a second page: it names the skipped devices once ("2 devices are skipped: not reachable now."), shows the options with their defaults, and its button runs the action, so a plain bulk action is two steps: tick, confirm. Operators get the dialog for Power as well. Send command and Back up keep their page (they have a command or a label to enter), and without JavaScript the bar's buttons still lead to the page. A bulk result offers "Audit log" to administrators only, "Back to devices" returns to the list as you left it (filter and sort), and the scope page no longer says "skipped" a third time under the list (#1145). The selected count of the bar is announced politely when it changes and "Update firmware" and "Send command" keep one accessible name on a phone (#1076)
