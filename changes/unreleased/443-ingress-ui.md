---
section: Added
user: Opened from the Home Assistant sidebar, TasmoFleet shows how you are signed in and no longer offers Sign out
---
In the Home Assistant app (opened from the sidebar), the account menu, the phone's account sheet and the drawer show "Signed in through Home Assistant" instead of Sign out, because Home Assistant owns that session. The Users page names the sign-in "Home Assistant", is view only, and points to Settings › People in Home Assistant (no Safeguards card, no second line under a Home Assistant user), the account page shows facts only (no display-name form, no email row), and the Sign-in tab lists the sidebar sign-in as a read-only row, calls the sign-in mode "Direct port", and shows its values as text with no confirm badge and no Test button, because a Home Assistant sign-in can never confirm a change. Nothing changes outside the Home Assistant app (#443)
