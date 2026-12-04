---
section: Added
user: Device backups can be filtered by search, chip type and tag, and a selection survives filter changes and page turns.
---
Device backups reuses the device list's filter bar (search, Chip and Tag), combined with the status chips (all of them must match), with the chip counts following the filter and the filter in the address, so a view such as the devices tagged "basement" that are older than 7 days can be linked. The selection now spans pages and filters: "Select all 23 filtered" takes the devices of the filtered list on every page, "5 selected (2 hidden by the filter)" counts the selected devices the filter hides, Clear selection empties it, and **Back up selected (5)** backs up every selected device, hidden ones included. The selection is kept in the browser's session storage for the tab and ends with the tab, with Clear selection and when the selected devices are sent. **Back up all now** is unchanged (#1198, thanks @Noschvie)
