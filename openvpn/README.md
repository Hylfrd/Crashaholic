# Bundled OpenVPN for Ubuntu 24.04 amd64

This directory contains Ubuntu 24.04 package builds of OpenVPN and the
non-glibc shared libraries it needs. The OpenVPN ELF metadata is adjusted to
add the private library RPATH; no source code is changed. `ctfagent` prefers
this copy and sets `LD_LIBRARY_PATH` only for the OpenVPN child process. The
RPATH keeps library lookup working when file capabilities enable Linux
secure-exec mode, which ignores `LD_LIBRARY_PATH`.

- OpenVPN: `2.6.19-0ubuntu0.24.04.5`
- Architecture: `linux/amd64`
- Base environment: Ubuntu 24.04
- Executable: `bin/openvpn`
- Private libraries: `lib/`
- Package copyright notices: `licenses/`

The glibc runtime and dynamic loader are intentionally not bundled. The target
must provide a compatible Ubuntu 24.04 glibc, `/dev/net/tun`, and the kernel
network-management permission required by OpenVPN.

To allow a normal local user to start OpenVPN without running all of
`ctfagent` as root:

```bash
sudo setcap cap_net_admin+ep /home/hylfrd/ctfagent/openvpn/bin/openvpn
getcap /home/hylfrd/ctfagent/openvpn/bin/openvpn
```

File capabilities do not override a container's capability bounding set. A
sandbox must still expose `/dev/net/tun` and permit `CAP_NET_ADMIN`, or run the
entire workload in a suitably configured user and network namespace.

The packages are redistributed under the licenses in `licenses/`. Their exact
Ubuntu versions and binary checksums are recorded in `manifest.json`.
