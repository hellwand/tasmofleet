---
section: Changed
user: GPIO templates are the last tab under Devices
---
The GPIO templates moved from a Policy tab to their own tab under Devices (#1457): the order is List, Policy, Device backups, Templates, and Policy keeps Rules, Deviating devices, History and Import / export. The page is at `/devices/templates` with its own "GPIO templates" header (no Policy header or summary), and its apply pages trail Devices / Templates / Apply. A GPIO template run's page says it was started from GPIO templates and leads back to them. Simple mode leaves Templates out of the menu, as it does Policy. Old links keep working: every address under `/policy/templates` answers a permanent redirect (308) to the same address below `/devices/templates`, query included, and the redirect is planned to go in 0.60.0.
