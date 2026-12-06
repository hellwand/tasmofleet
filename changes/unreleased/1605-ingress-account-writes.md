---
section: Security
---
Home Assistant users can no longer set a display name in TasmoFleet: the server now refuses `POST /account/name` on the ingress listener, as the account page already hid the form, and every refused account change inside Home Assistant says that name, role and sign-in come from Home Assistant (#1605)
