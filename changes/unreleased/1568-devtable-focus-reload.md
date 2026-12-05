---
section: Fixed
user: The keyboard focus stays on the control you were on when the Devices list refreshes
---
The Devices list no longer drops the keyboard focus when it refreshes after a device event: the sort links, the Columns button, the select-all box, the row and card checkboxes, the links and menus in a row and the power switches keep the focus (or, when their device left the list, the same column of the row that took its place), so a keyboard or screen-reader user no longer starts again from the top of the page every few seconds, and a power switch toggled with Space can be toggled again. A refresh never takes the focus from a field outside the list (#1568, #1522)
