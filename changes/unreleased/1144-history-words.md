---
section: Changed
user: The policy history and its revert dialog are written in plain words.
---
A version imported from the configuration variable reads "Imported from the configuration file" by "System", a change reads "Expected value set to 60", "Expected value 60 → 300" or "Disabled" instead of the stored `expected "60" -> "300"`, and the revert dialog is titled "Revert rules to version N". The note about folded quick saves now sits above the list of versions, and typing "System" in the audit filter finds the import too (#1144)
