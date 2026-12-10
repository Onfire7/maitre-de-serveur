---
status: accepted
---

# A Service may run its own containers and virtual machines

Settled 2026-12-10. The Catalog entry `t3-code` runs coding agents in a sandbox, and t3-code-os 1.1.0 lets them run their own rootless Podman containers and QEMU virtual machines inside the Service (that project's ADR 0002). Its template asks for four options Maître did not support: `AddDevice=/dev/kvm`, `AddDevice=/dev/fuse`, `Unmask=/sys/fs/cgroup` and `SecurityLabelNested=true`. Each was tried under SELinux enforcing on Fedora 42 with the Node's packages (container-selinux 2.247.0, selinux-policy 42.24, Podman 5.8.2), rootful as a Node runs Services, with the volumes on a mergerfs Pool mounted with the Pool's own options. The Service ran t3-code-os's acceptance checks: rootless Podman inside, a 64 MiB limit on a nested container, KVM for uid 1000, CirrOS booting under KVM, two VMs reaching the container and each other, and a GTK window on Xvfb. All passed with no AVC denial.

**The devices need no rule.** container-selinux already lets every container read, write and ioctl `kvm_device_t` and `fuse_device_t`. On top of that, rootful Podman creates each `AddDevice` node inside the container's own `/dev`, where it is labelled `container_file_t`, not with the host device's type. `/dev/fuse` is really needed: the kernel's overlay cannot use a mergerfs upper directory, so the Podman inside stores its containers with fuse-overlayfs, and without the device it cannot start any. Both devices are supported with no change to the Node image. `/dev/kvm` is mode 0666 by systemd's udev rule, so uid 1000 opens it.

**`Unmask=/sys/fs/cgroup` runs under a type of Maître's own.** It makes the container's cgroup namespace writable, so the container can delegate a subtree to the user that runs the Podman inside. container-selinux allows that write only through the `container_manage_cgroup` boolean, which applies to every container on the Node. Its `container_engine_t` type is meant for this case, but it is much wider: it can mount any filesystem, relabel files and request kernel modules. So the Node image carries `maitre_nested_container_t`, in `image/selinux/maitre_nested.te`. That type has `container_t`'s attributes and `container_t`'s own rules, so it inherits everything `container_t` has. On top of that it gets exactly what the Podman inside was seen to be denied:
- managing cgroups;
- mounting cgroup2, devpts and sysfs for its containers;
- mounting over `/dev/null` and `/proc/sys` paths, which are the masks it puts on its containers.

The Node's render adds `SecurityLabelType=maitre_nested_container_t` to a container that unmasks exactly `/sys/fs/cgroup`. It goes after the body the grant check reads, because it is the Node's half of that one grant, not an option of its own. An entry still cannot name a label. Only that `Unmask` value is supported. The image build compiles the module against the same base, and fails unless the type equals `container_t` plus the permissions listed in `maitre_nested.expected`. So an update of container-selinux cannot quietly widen it or leave it behind.

**`SecurityLabelNested` is not needed.** The Podman inside sees SELinux as off, so its containers are unlabelled inside the outer container, and the outer container's label still holds them. That is the same confinement as setting `label = false` in its `containers.conf`, and it needs no setting at all. `label=nested` would only help with the Node-wide `container_modify_selinux_labels` boolean. Under `container_t` it also stopped Nix inside from opening a terminal. `catalog-check` tells an entry to remove it.

**A writable cgroup namespace cannot raise the Service's limits.** The kernel refuses writes to the namespace root's own resource files from inside the namespace, even for root, and even with SELinux permissive. Only `cgroup.procs`, `cgroup.threads` and `cgroup.subtree_control` are writable there. A `Memory=` set on the Service holds, and the Podman inside can only divide what the Service has.

**A fresh `/proc` stays refused, so Nix inside builds without its sandbox.** Added 2026-12-10 (issue 30). Nix tests at startup whether it can mount a new `/proc` in a user and PID namespace of its own. Under `maitre_nested_container_t`, as under `container_t`, SELinux denies it (`{ mount }` on `proc_t:filesystem`), and Nix turns its build sandbox off; builds still work. The rule is not added, because it would not give Nix its sandbox. Tried on Boulder with SELinux off for the container (`label=disable`): the kernel itself refuses the mount, "Operation not permitted", while Podman's masks cover parts of `/proc`. It allows the mount only with every mask removed as well (`unmask=ALL`), which uncovers `/proc/kcore`, `/proc/keys` and a writable `/proc/sys` in the Service. That is a much wider grant than this ADR's, for one program's sandbox inside a container that already confines it. The Podman inside is not affected: it starts containers without that mount and was never seen denied it. The denial stays in the kernel's journal each time Nix starts.

## Considered options

- **`container_manage_cgroup` on.** One line in the image, but every container on every Node could then manage its cgroups.
- **`container_engine_t`.** Upstream and maintained, but its mount and relabel rules give far more than the Podman inside was seen to need.
- **A type from container-selinux's `container_domain_template`.** Its capabilities are wider than `container_t`'s (`sys_admin` without the boolean that guards it for `container_t`). Copying `container_t`'s attributes and rules keeps the type's base exactly `container_t`.
- **`container_use_devices` for the devices.** Allows every device, and turned out not to be needed for these two.

## Consequences

- The Node image ships its first SELinux module. It is built in a stage of the image's own Containerfile with `selinux-policy-devel` and installed with `semodule -i` before `bootc container lint`. The next bootc update must be checked to still carry it (decision 319: a change under `/etc` once broke `bootc upgrade`).
- t3-code-os drops `SecurityLabelNested=true` from its entry and template. With the `containers` and `vms` features off, the Service runs as plain `container_t`.
- The same observation about rootful device nodes bears on the other devices `catalog-check` refuses (serial sticks, `/dev/net/tun`). This ADR does not change them; each still needs its own try on a Node.
