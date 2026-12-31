# Catalog entries that need features

Entries that declare grants (docs/popularity-and-grants.md), the ones changed to avoid needing one, and the apps waiting on support Maître does not have yet. Kept up to date as entries are added.

## Easiest to test first: ESPHome

ESPHome exercises an optional grant with the least in the way:

- one small container, no account to create, no hardware needed;
- its one feature, `discovery` (`Network=host`), changes what you can see from outside:
  - **on**: the page answers at `http://<node address>:6052/` directly as well as at `esphome.local`, and the unit has `Network=host` and no `PublishPort=`;
  - **off**: only `esphome.local` answers, the unit has Maître's network and a loopback `PublishPort=`, and `ESPHOME_DASHBOARD_USE_PING=true`;
- the Console's question shows the reason and the switch, and "Install without discovery" signs no grant.

To test it on a Node: install it twice under two names, once with discovery allowed and once without, and compare `/etc/containers/systemd/<name>.container`, `ss -ltnp | grep 6052`, and the grants listed in the Service's menu. A second Service with discovery on must be refused, since port 6052 is taken.

Next easiest: Home Assistant (the same single feature, but a 1.5 GB image and an owner account to create), then Emby (a device setting and a GPU, but no account outside the Node), then Plex (two features, a Plex account, and a GPU for the second).

## Entries with optional grants

| Entry | Feature | Grant | Without it |
|---|---|---|---|
| ESPHome | discovery | `Network=host` | Devices checked by ping, updated by address |
| Home Assistant | discovery | `Network=host` | Devices added by address; HomeKit and self-discovering integrations do not work |
| Plex | discovery | `Network=host` | Apps find the server through the Plex account; claim it with a token |
| Plex | hardware_transcoding | `AddDevice=` the GPU picked (device setting, `video`) | The processor transcodes |
| Emby | hardware_transcoding | `AddDevice=` the GPU picked (device setting, `video`) | The processor transcodes |

## Entries with required grants

They do not run without these, so the Console offers only to install them with the grants or not at all.

| Entry | Grant | Why |
|---|---|---|
| Gluetun | `AddDevice=/dev/net/tun`, `AddCapability=NET_ADMIN` | The tunnel's device, and its routes and firewall |
| Homebridge | `Network=host` | Apple Home finds and pairs with it by mDNS |
| Beszel Agent | `Network=host` | Reads the Node's own network interfaces; the hub reaches it on port 45876 |
| wg-easy | `AddCapability=NET_ADMIN`, `AddCapability=NET_RAW`, `Sysctl=net.ipv4.ip_forward=1`, `Sysctl=net.ipv4.conf.all.src_valid_mark=1` | The WireGuard interface, its firewall (legacy iptables needs raw sockets), and forwarding in its own network |
| SmokePing | `AddCapability=NET_RAW` | Alpine's fping carries `cap_net_raw=+ep` and cannot start without it |

## Entries changed to need no grant

| Entry | What the source asked for | What the entry does instead |
|---|---|---|
| Node-RED | `network_mode: host` | Its own network; it reaches MQTT and Home Assistant by address |
| Homarr | The Docker socket | Dropped; its container view does not work |
| Plex | `/dev/dvb` (TV tuners) | Dropped until other devices are supported |
| Mosquitto | A config file the user writes | The image's own `/mosquitto-no-auth.conf`; no passwords |
| Ollama | AMD GPU devices (`/dev/kfd`, `/dev/dri`) | Runs on the processor |
| Emby | Raspberry Pi devices (`/dev/vchiq`, `/dev/video1x`) and its HTTPS port | Dropped; Maître serves the page |
| Heimdall | Port 443 of the Node | Dropped; the Node's web server holds it |
| Open WebUI | The NVIDIA runtime (CasaOS's file, `GlobalArgs=--runtime nvidia`) | Converted from Big Bear's file instead, which has none |
| Homepage | The Docker socket | Dropped; its container discovery and Docker widgets do not work |
| Deluge | The whole of CasaOS's `/DATA` | The shared downloads volume instead |
| wg-easy | `AddCapability=SYS_MODULE` and the Node's `/lib/modules`, to load kernel modules itself | Dropped; the Node's kernel loads WireGuard and the firewall modules when the container asks |
| Beszel Agent | The Docker socket, for figures per container | Dropped; it shows the Node's figures only |

## Waiting on support

Each of these fails `catalog-check` with what Maître needs: SELinux work to be checked on a real Node, except NVIDIA, which needs a design of its own:

| Needs | Apps |
|---|---|
| Serial devices (`container_use_devices`, off on Fedora, or a narrower rule) | Zigbee2MQTT, Z-Wave JS UI, Home Assistant's radio sticks, ESPHome flashing over USB from the Node |
| `/dev/net/tun` (the same rule) | WireGuard, Tailscale, Gluetun |
| `/dev/kfd` (the same rule) | Ollama on AMD GPUs |
| NVIDIA's container runtime or CDI devices (a design, and drivers in the image) | Ollama, Open WebUI, Jellyfin, Plex and Immich on NVIDIA GPUs |
| The Podman socket (SELinux without `label=disable`) | Dozzle, Portainer, Homarr's and Homepage's container views (both are in, without them) |
| Bluetooth over the system bus (BlueZ in the image, and SELinux to the bus) | Home Assistant's Bluetooth |

`Network=host` for one component of an entry of several is not supported either (`catalog-check`: Maître would need to leave out that component's own networks and reach the others through the Node). Beszel is two entries because of it: the hub, and the agent on its own with the grant.

## Left out for other reasons

| App | Why |
|---|---|
| Kiwix | Exits with no `.zim` file, so it would fail its health check until someone adds content; needs a way to start with a library to download |
| Kopia (Big Bear's) | Its image serves HTTPS on its own port, which Maître's proxy cannot reach; it also asks for SYS_ADMIN, the Docker socket and Docker's volumes |
| Firefly (CasaOS) | Not Firefly III: a VPN app needing `/dev/net/tun` |
| Readarr | Archived upstream in June 2025, its LinuxServer image deprecated |
| Pingvin Share | Archived upstream in May 2026 |
| Kimai (Big Bear's) | LinuxServer's image needs a MySQL or MariaDB it does not bundle; an entry would add one |
| OpenSpeedTest | A browser's speed to the Node, which LibreSpeed already measures; SmokePing took its place in batch 11 |

SABnzbd stood here for its host-name check; it is in since batch 7: SABnzbd allows a Host ending in `.local` as an mDNS name, and the Node's proxy always presents `<name>.local`.
