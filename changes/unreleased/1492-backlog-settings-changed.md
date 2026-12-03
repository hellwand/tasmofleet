---
section: Fixed
user: A Backlog that sets a value now reads "Settings changed" in the bulk result.
---
Bulk command result: a Backlog now reads "Settings changed" when any of its parts sets a value, and "Done" when its parts only switch, read or pace (Delay); before, every Backlog read "Done". Delay, Restart 99 and Status 12 or higher on their own now read "Done" too, as they set nothing (#1492)
