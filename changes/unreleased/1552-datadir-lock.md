---
section: Fixed
user: A second TasmoFleet server on the same data directory is refused instead of knocking the running one off the broker.
---
Running `tasmofleet` a second time on the same data directory (for example `docker exec tasmofleet tasmofleet`, which means `serve`) is refused at once with "another TasmoFleet server is already running" instead of opening the database, taking the live server's MQTT client id and starting background jobs. The server holds an exclusive lock on `tasmofleet.lock` in the data directory, which the system frees when the process ends, so a crash leaves nothing stale. CLI commands such as `tasmofleet user` and `tasmofleet sessions revoke` still run beside the server. On a file system without lock support (some Unraid shares) the server starts with a warning (#1552)
