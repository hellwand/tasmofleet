# Devices on a second broker: bridge it

TasmoFleet talks to exactly one MQTT broker. Devices that report to another broker (a second site, a separate network)
can be managed all the same: let that broker pass their messages on to the broker TasmoFleet uses, and the commands back.
Mosquitto calls this a bridge, and the remote broker does it on its own.

On this page the **main broker** is the one TasmoFleet uses, and the **remote broker** is the one the other devices
report to. Nothing changes on the devices: their `MqttHost` stays the remote broker. The example was tried with two
Mosquitto 2.1.4 brokers.

## Before you start

- **Every device topic must be unique across both brokers.** With a `plug` on each of them, both plugs would answer the
  same command. Tasmota's own default (`tasmota_` and the end of the MAC) is unique; check the ones you named yourself.
- **The topic prefixes stay `cmnd`, `stat` and `tele`**, with the FullTopic `%prefix%/%topic%/`, on both sides. Do not add
  a prefix in the bridge: TasmoFleet would not recognise the topics.
- **TasmoFleet must know the remote network.** It only offers devices whose address lies in its device networks. Add the
  remote site's network (for example `192.168.40.0/24`) under System, Network & discovery, Device networks.
- **One TasmoFleet per broker.** Do not let two TasmoFleet instances manage the same devices, whether on one broker or
  through a bridge: each applies its own policy, schedules and updates, and neither knows what the other one does. If a
  TasmoFleet already runs at the remote site, do not bridge its devices into this one.

## 1. A login for the bridge on the main broker

The bridge speaks for the devices behind it, so it needs the rights of a device. With the
[broker ACL](mqtt-broker-acl.md), add a login of its own to the main broker's `acl_file`:

```
user bridge-garden
topic read cmnd/#
topic write stat/#
topic write tele/#
topic write tasmota/discovery/#
```

Give it a password with `mosquitto_passwd` and reload the broker.

The bridge receives what it may read. With `cmnd/#` that is every command on the main broker, with the passwords in it,
also the commands for devices that are not behind the bridge. If other people run the remote broker, or can read along on
it, name the devices one by one instead, here and in step 2 (`topic read cmnd/garden-plug/#`), and add a line for each
group topic you use (`cmnd/tasmotas/#` is Tasmota's default one).

## 2. The connection on the remote broker

Add this to the remote broker's configuration (a file in its `include_dir`, or at the end of `mosquitto.conf`) and restart
it.

```
connection main
address broker.example.org:8883
bridge_cafile /mosquitto/config/main-ca.crt
remote_username bridge-garden
remote_password the-password-from-step-1
remote_clientid bridge-garden
cleansession true
keepalive_interval 10
notifications false

topic tele/# out
topic stat/# out
topic tasmota/discovery/# out
topic cmnd/# in
```

- **`out` and `in`** are seen from the remote broker: what the devices report goes out to the main broker, commands come
  in. Do not use `both`: messages could go round in circles, and each broker's devices would show up on the other.
- **TLS:** `bridge_cafile` is the CA that signed the main broker's certificate, and the name in `address` must be in that
  certificate. For a certificate from a public CA use `bridge_capath /etc/ssl/certs`. Without one of these lines the bridge
  connects in clear, with the passwords and the complete device backups that cross it: only do that inside a VPN.
- **`cleansession true` and `keepalive_interval 10`**: the main broker keeps nothing for a bridge that is away, and notices
  after about 15 seconds that it is gone (with the default of 60 it takes 90). A command sent in those seconds can still
  arrive late, when the link is back; one sent after them is dropped.
- **No QoS after the direction** means QoS 0, what Tasmota and TasmoFleet use themselves. A higher one can deliver a
  command twice.
- **`notifications false`**: the bridge does not publish its own state on either broker. TasmoFleet does not use it.

The remote broker opens the connection, so only the main broker has to be reachable (usually port 8883); the remote site
needs no open port.

## 3. Check it

1. On the main broker, watch for the remote devices. Each one that is online has a retained `Online`:

   ```
   mosquitto_sub -h broker.example.org -p 8883 --cafile main-ca.crt -u tasmofleet -P '...' -t 'tele/+/LWT' -v
   ```

2. In TasmoFleet, open Devices, Add devices: the remote devices are listed under Discovered. With Tasmota's discovery on
   (`SetOption19 0`, the default) that is quick; without it TasmoFleet asks each new topic for its address, which takes
   longer. A device listed under "Seen on MQTT, not identified yet" says why it cannot be added, for example because its
   address is outside the device networks.
3. Add one and open its Console. A harmless `Status 2` answers with its firmware version.

If the device is listed but the command gets no answer, the way back is missing: check the `topic cmnd/# in` line and the
bridge login's right to read `cmnd/#`. If nothing is listed in either place and
the `mosquitto_sub` above shows nothing either, the remote broker's log says why the bridge does not connect.

## What to expect

- **TasmoFleet never sees the remote broker.** It shows no state for it and does not notice when the bridge is down. The
  main broker keeps the last `Online` of every device behind it, so such a device looks online until it has been silent
  for a while (by default eleven minutes), and longer if TasmoFleet reaches it over HTTP. Commands over MQTT get no
  answer until the bridge is back.
- **The device's settings name the other broker.** A device shows the remote broker as its MQTT host, with the
  note "Differs from broker host". That is right: do not "correct" it. If you use the policy rule "Use one MQTT broker",
  leave these devices out under its Applies to: Make compliant would point them at the main broker, and a device that cannot reach
  that one is gone from MQTT.
- **TasmoFleet reads over MQTT as soon as it has heard the device on the main broker.** For changes, backups and restores
  the [usual conditions](security/mqtt-transport.md) apply, as for any device.
- **Not everything goes over MQTT.** Where TasmoFleet cannot reach the device's own address, what needs HTTP does not
  work ([what uses HTTP](security/mqtt-transport.md)), and for an update the device itself must reach the firmware
  address in its OtaUrl.
- **Backups and passwords cross the bridge**, and whoever may read `stat/#` on the remote broker can read them there.
  Give the remote broker an [ACL](mqtt-broker-acl.md) too.

TasmoFleet cannot connect to several brokers itself; that idea is
[#1351](https://github.com/hellwand/tasmofleet/issues/1351).
