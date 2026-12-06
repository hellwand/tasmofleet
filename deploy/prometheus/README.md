# Prometheus scrape example

`/metrics` needs a bearer token unless the scrape comes from a direct loopback
peer (no forwarding headers). Set the token on the tasmofleet settings page
(System, Settings, General, "Prometheus access token"), or fix it in the container with
`TASMOFLEET_METRICS_TOKEN` / `TASMOFLEET_METRICS_TOKEN_FILE` (e.g. a 0600 file
under `/data`; the variable then wins and locks the field). Give Prometheus
the same value in a file.
Never inline it in `prometheus.yml`.

The running version is the label `version` of `tasmofleet_build_info{version,decoder}` (`decoder` is
`true` when decode-config is usable); the example Grafana dashboard shows it. It is also in the
start-up log line `tasmofleet starting version=... go=... decoder=...`.

Without `TASMOFLEET_TRUSTED_PROXIES`, a certificate or `TASMOFLEET_ALLOW_INSECURE_HTTP`, the UI on 8080
serves HTTPS with a self-signed certificate (kept in `/data/tls/cert.pem`). The example is for that
default: scheme `https` with a `tls_config` that accepts the certificate, and an `https://` probe with a
blackbox module that has the same `tls_config`. Plain `http` works only when `TASMOFLEET_TRUSTED_PROXIES`
or `TASMOFLEET_ALLOW_INSECURE_HTTP` is set: then use scheme `http`, drop the `tls_config` and probe
`http://` with the module `http_2xx`.

To check the certificate instead of skipping the check, copy `/data/tls/cert.pem` next to Prometheus
and set `ca_file` to it with `server_name: localhost`: the certificate names `localhost`, the
container's host name, the host of `TASMOFLEET_PUBLIC_URL` and the names in `TASMOFLEET_TLS_SANS`; by
default not the container IP. tasmofleet
renews the certificate 30 days before it expires; copy it again then.

```yaml
scrape_configs:
  - job_name: tasmofleet
    scheme: https                 # http only with TASMOFLEET_TRUSTED_PROXIES or TASMOFLEET_ALLOW_INSECURE_HTTP
    metrics_path: /metrics
    tls_config:
      insecure_skip_verify: true  # or ca_file: <copy of cert.pem> and server_name: localhost
    authorization:
      type: Bearer
      credentials_file: /etc/prometheus/secrets/tasmofleet-metrics-token
    static_configs:
      - targets: ["192.168.1.10:8080"]   # example: container IP, UI port

  # Liveness via the blackbox exporter: /healthz needs no token.
  - job_name: tasmofleet-healthz
    metrics_path: /probe
    params:
      module: [https_2xx_self_signed]
    static_configs:
      - targets: ["https://192.168.1.10:8080/healthz"]
    relabel_configs:
      - source_labels: [__address__]
        target_label: __param_target
      - target_label: __address__
        replacement: blackbox-exporter:9115
```

The module in the blackbox exporter's `blackbox.yml`:

```yaml
modules:
  https_2xx_self_signed:
    prober: http
    http:
      tls_config:
        insecure_skip_verify: true  # or ca_file and server_name: localhost, as above
```

The setting "Device names in the metrics" (System, Settings, General, off by default) adds per-device
series: the `tasmofleet_device_*` gauges and one backup gauge per device. When it is off, the backup
gauge is one series `device="fleet"`, the oldest "latest backup" of the fleet. See
[metrics](../../docs/metrics.md).
