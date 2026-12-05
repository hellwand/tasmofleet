---
section: Fixed
user: Leaving a sign-in or sign-out page early no longer logs an error
---
A request to a sign-in, sign-out or message page that the browser drops (seen with Sign out) is now a debug line and status 499, as on every other page, instead of an ERROR "render auth page: context canceled" and a 500 (#1549)
