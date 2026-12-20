# Maître De Serveur

An appliance Linux distribution and management app that lets non-technical hobbyists run a home lab of containerised apps on bare-metal machines, with as little software on the host as possible so updates never need hands-on intervention.

## Language

**Maître De Serveur**:
The project as a whole: Maître Server, Maître Desktop, and the Catalog. Informally "Maître".
_Avoid_: MDS, the platform

**Maître Server**:
The appliance operating system installed on every Node, including the agent that manages it.
_Avoid_: The OS, the distro, the agent (when meaning the whole OS)

**Maître Desktop**:
The native desktop application that administers a Fleet. Informally "Maître".
_Avoid_: The app, the client, the web UI

**Console**:
The administration interface inside Maître Desktop.
_Avoid_: Dashboard, admin panel, control panel

**Trusted Device**:
An installation of Maître Desktop whose key has been approved to administer a Fleet.
_Avoid_: User, account, login, client

**Pairing**:
The act of approving a new Trusted Device or a new Node by confirming that the short code on the machine's own screen matches the one in the Console (ADR 0005).
_Avoid_: Enrollment, registration, login, pairing PIN

**Recovery Phrase**:
A one-time secret shown when a Fleet is created that can approve a new Trusted Device when all others are lost.
_Avoid_: Backup code, master password

**Node**:
A single bare-metal machine running the Maître distro and enrolled in a Fleet.
_Avoid_: Server, host, machine, box

**Fleet**:
The set of Nodes administered together from one management app, typically everything in one home.
_Avoid_: Cluster, site, group

**Service**:
A containerised app the user has chosen to run on a Node, as the user sees it (name, settings, status).
_Avoid_: Container, app, workload, pod

**Page**:
A web UI a Service offers, opened from the sidebar. A Service has zero or more Pages; its exposure level is set per Page, defaulting from the Service.
_Avoid_: Frame, tab, web UI, link

**Tunnel**:
A Service whose only job is to carry other Services' traffic (a VPN client such as gluetun). A Service attached to a Tunnel shares its network, lives on its Node, and starts, stops and moves with it.
_Avoid_: VPN container, gateway, group, stack

**Provisioning**:
The guided process that turns a freshly installed machine into a Node of an existing Fleet.
_Avoid_: Joining, bootstrapping, onboarding

**Catalog**:
The curated list of Service templates the user can install from, maintained in a public git repository.
_Avoid_: App store, marketplace, registry

**Installer**:
The bootable media that turns a bare machine into a Node, driven from the management app with the machine's own screen used only to confirm pairing.
_Avoid_: ISO, live USB, setup disk

**Config Partition**:
The small partition the Installer creates next to the OS, holding the Node's key and its copy of the Fleet database; it is what survives a reinstall and what gets backed up to Drives.
_Avoid_: State partition, /var

## Storage

**Drive**:
A physical disk on one Node, adopted or formatted, carrying automatic tags (ssd, hdd, usb, size, Node) and user tags.
_Avoid_: Disk, device, volume

**Storage Space**:
A Fleet-wide, named set of Drives that always hold the same kind of data, chosen by a rule (tags, Nodes, or every Drive). Services point at Spaces, never at Drives. Informally "Space". Replaces the retired term Tier (decision 128).
_Avoid_: Tier, storage class, storage location, share, bin

**Pool**:
What a Node builds for a Space out of the Drives available to it. Always a MergerFS mount, even over a single Drive.
_Avoid_: Mount, array, volume group

**Placement**:
A Space's rule for which of its Drives receives new data: local first, most free space, or highest free share.
_Avoid_: Mode, topology, replication type

**Spanning**:
A Space option that merges the Space's Pools on every Node into one view, with the parts on an unreachable Node unavailable until it returns.
_Avoid_: Replication, sync

**Exclusive**:
A Space option meaning a Drive that matches its rule serves this Space alone.
_Avoid_: Dedicated, locked

**Default Space**:
The one Space new Service volumes go to unless the user picks another. A Fleet with no Default Space cannot install Services.
_Avoid_: Primary, main storage

**Scratch Space**:
The one Space, with no protection, that Services' scratch volumes go to unless the user picks another, on every Node with a Drive in it. A Fleet may have none; scratch volumes then go to the Default Space (decision 335).
_Avoid_: Cache space, temp space, tmp

**Scratch volume**:
A Service volume the Catalog marks as holding data the Service can make again: a cache, kept between starts, or temporary, emptied every time the Service starts. A move to another Node leaves it behind.
_Avoid_: Temp volume, ephemeral volume

**Parity Drive**:
A Drive on a Node dedicated to SnapRAID parity for the Spaces on that Node's other Drives that have a Parity Level. Excluded from all Spaces (ADR 0009).
_Avoid_: Parity disk, backup drive

**Parity Level**:
A Space option (Off, 1, 2): how many failed Drives on one Node its files survive, from that Node's Parity Drives. Updated on a schedule, so recent changes are not yet covered.
_Avoid_: RAID level, redundancy

A Space option (1, 2, 3, no more than its Drives on separate disks): the minimum number of Drives holding each of its files. The agent copies a file soon after it changes and checks every file hourly.
A Space option (1, 2, 3): the minimum number of Drives holding each of its files, kept by a pass the agent runs.
_Avoid_: Replicas, mirrors, duplicates

**Mirrored Drive**:
Two whole disks formatted together as btrfs RAID1, seen and used as a single Drive. For app data and databases. Belongs only to Mirrored Spaces, which take no other Drives.
_Avoid_: RAID1 pair, mirror set

**Drain**:
Moving a Drive's files to other Drives of the same Spaces before the Drive leaves them; the Drive stays readable but takes no new files meanwhile.
_Avoid_: Evacuate, migrate (for this), empty

**Adopt**:
Bringing an existing Drive and its data into a Node without reformatting it.
_Avoid_: Import, mount, attach

**Unsorted**:
Files found at the root of an adopted Drive that belong to no Space; the File Manager moves them into one.
_Avoid_: Loose files, legacy data

**Orphan Folder**:
A folder on a Drive left by a Space that no longer exists. Never deleted by a Node.
_Avoid_: Stale folder, leftover

## Exposure

**Private**:
Exposure level of a Service reachable only on the local network.

**Remote**:
Exposure level of a Service reachable on the local network and over the Fleet's overlay network, never from the open internet. The default.
_Avoid_: VPN-only, tailnet-only

**Public**:
Exposure level of a Service reachable from the open internet, either through a relay (Funnel) or directly at one or more addresses the user owns.
_Avoid_: Exposed, published, external

**Domain**:
A name on the internet the user owns and points at the home. A Fleet has a main domain, which a new Public Service's address defaults under, and any number of further ones (decision 332). A Service answers at one or more addresses, under these domains or not; the first is its main address, the one its links open.
_Avoid_: Hostname, zone, URL (for the domain)

**Infrastructure Service**:
A Service the local network itself depends on (DHCP, DNS). Its Node keeps a reserved address and starts it before anything that waits for the network.
_Avoid_: System service, core service

**Member**:
A non-admin person (family, friend) granted access to specific Public Services. Not part of v1; reserved so the model stays ready for it.
_Avoid_: User, guest, viewer

## Console

**Fleet page**:
The area of the Console for administering the Fleet itself (Nodes, Storage, Devices, Updates, remote access) rather than using its Services.
_Avoid_: Settings, admin, config

**Service Configuration**:
The Console page where a Service's settings beyond its install form are changed: its network choice, Pages, fixed address, exposure and container options, with the rendered configuration shown read-only. Changes apply with a restart. ADR 0010 and the code call it Setup, its earlier name.
_Avoid_: Setup, Advanced settings, config editor, YAML

**Configuration Wizard**:
The steps a Catalog entry declares for installing its Service, run by the Console once at install: its settings, grouped into pages, and the facts the person needs for the app's own first-run setup, with the Service's Page opened in place once it answers. Not Service Configuration, which is for changes afterwards.
_Avoid_: Walkthrough, onboarding, guided install, Service Configuration Wizard, setup wizard (which is the app's own)

**Terminal**:
A shell or command running inside one of a Service's containers, opened from the Console by a Trusted Device, with keystrokes in and output out. It belongs to the Service's Node: it keeps running when no Console is attached, any Trusted Device may attach to it, and it ends when its command exits, when it is ended, or when its container stops. A Service command is a Terminal that starts with the command its Catalog entry declares.
_Avoid_: Console, Service console, shell, exec, SSH

**Service status**:
One of four words the Console uses for a Service: **Online** (running and healthy), **Starting** (starting, or being updated), **Stopped** (stopped by the user), **Attention** (failed, running but unhealthy, or restart-looping).
_Avoid_: Up, down, healthy (for Services), crashed, degraded

**Connection**:
Which Node the Console reads the Fleet through (the anchor, decision 159) and by which way: at home (a LAN address), over Tailscale, at your domain, or by an address typed in. The Console tries every way to every Node in turn; the user can pin one from the Connection chooser (decision 284). The other Nodes are reached directly when the Console can, and through the Relay when it cannot.
_Avoid_: Endpoint, route, transport (for the user-facing choice)

**Relay**:
The anchor carrying a Trusted Device's connection to another Node of the Fleet, unread and unchanged, when the Device does not reach that Node itself. One hop, and only to the Fleet's own Nodes. Nothing else is the Relay: a Node carrying a connection to another Node's Service (ADR 0010) carries it, and the Desktop's loopback proxies forward.
_Avoid_: Tunnel, proxy, forward, hop

**Node status**:
One of five words the Console uses for a Node: **Healthy** (reachable and reporting no problem), **Unreachable** (neither the Console nor the anchor reaches it), **Provisioning** (being installed or restored), **Updating** (applying a Maître Server update), **Attention** (reachable but reporting a problem, such as a rollback or a Pool missing a Drive).
_Avoid_: Online/offline (for Nodes), up, down, degraded
