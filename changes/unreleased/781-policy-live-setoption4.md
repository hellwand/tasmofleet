---
section: Changed
user: The policy page shows a setting changed elsewhere at once, also on devices with SetOption4 1.
---
The policy live view also takes the replies of devices with `SetOption4 1`, which answer on `stat/<topic>/<COMMAND>`: a setting changed from a console or another tool shows up at once instead of at the next periodic read (#781)
