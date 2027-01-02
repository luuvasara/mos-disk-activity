<img src="images/disk-activity.png" alt="Disk Activity icon" width="96" align="right">

# mos-disk-activity

A plugin for [MOS](https://docs.mos-official.net/), the Modular Operating System for servers and homelabs. It shows disk activity on a NAS (network-attached storage): which Docker container, LXC container, virtual machine (VM) or program keeps a hard disk awake or busy, which file or folder it used, and when. Use it to find out why a disk does not spin down.

## Why this plugin

A hard disk that should sleep but does not uses power and makes noise. MOS 0.6.4 spins disks down on a timer, but nothing shows which program woke one. Finding it then means stopping containers one by one and waiting each time. This plugin was made to name the program and the file instead.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/screenshot-1-dark.png">
  <img src="images/screenshot-1.png" alt="Disk Activity page: each disk, whether it is awake, and who used it last">
</picture>

*You see which program or container used each disk last.*

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="images/screenshot-2-dark.png">
  <img src="images/screenshot-2.png" alt="The history: for each access the container or program, what it did, the file, the disk and the time">
</picture>

*The history names the file each program or container touched.*

## Install

Open Settings, System Configuration, MOS Hub Settings and add [mos-templates](https://github.com/luuvasara/mos-templates), the list of our plugins and app templates: `https://github.com/luuvasara/mos-templates`. Then install "Disk Activity" from the hub. Watching starts at once.

To build the package yourself: `./build.sh` (needs git and Docker) writes `dist/disk-activity-*.deb`. `./test.sh` runs the tests; its second part needs a privileged container.

## Use

Open the plugin page:

- One row per disk: asleep or awake (as MOS knows it), who used it last, when a file on it was last accessed and when the disk last did any reading or writing.
- History below: who, what (opened, read, wrote, listed), which path, which disk, when and how often. Filter it by disk.
- Settings: "Watching" (on or off, default on) and "Lines of history kept" (100 to 5000, default 1000).
- Buttons: "Save history", "Delete saved", "Clear".

To find what wakes a disk: let it fall asleep, wait until it is awake again, and read the newest lines for that disk.

From a terminal, as root: `mos-disk-activity status` prints the same as JSON.

## How it works

The Linux kernel reports file accesses (fanotify) on each mounted disk and pool under `/mnt`, `/var/mergerfs` and `/var/snapraid`. The process is then named from `/proc`: a container by its control group and Docker's own list, a virtual machine by the facts of its QEMU process and libvirt control group. A container's own paths are turned into the server's paths.

In a mergerfs pool the program opens a file in the pool and mergerfs opens it on one disk. Both are reported; the two are joined by the file's name, so the history shows the program and the disk.

It reads only. It does not open, list or query anything on a disk on its own, and runs no SMART commands. Every 10 seconds it asks each mergerfs pool which folders it is made of, so a disk added to a running pool is named too. The disk states come from MOS, which asks with `smartctl -n standby`.

## Who can be named, and who cannot

| Access by | Shown as |
| --- | --- |
| program on the server, shell | its name and the program that started it |
| Docker or LXC container | the container's name and the program in it |
| virtual machine using a disk image file or a shared folder (virtiofs) | the VM's name, not the program inside the guest |
| SMB (Windows file sharing) client | `smbd` and the client's address |
| NFS client | `nfsd`; the kernel does not say which client |
| the same through a mergerfs pool | the same, with the disk that was used |

A read that memory answers is listed like any other, although the disk did no work for it: compare with the time of the disk's last reading or writing.

Not seen at all:

- Asking only for a file's size, date or existence (`stat`), deleting and renaming. These can wake a disk; the page then shows disk I/O with no file access near it.
- Reads and writes through memory mapping (mmap). The opening of the file is seen.
- Creating an empty folder, and changes of owner or mode.
- A whole disk or partition handed to a VM, and file system work such as scrubs, parity syncs and journal writes: only the I/O counter shows them.
- Disk I/O is not counted for ZFS, which has no line of its own in the kernel's counters, nor for a btrfs pool over several disks, where only one of them would be counted. The page says "not measured" there, and why.
- A program that ends within microseconds may be listed as "a program that had already ended", ex. `cat` on a small file.
- For a file that stays busy, the kernel is asked to report it again only every 10 seconds. A second program that already had the file open can appear up to 10 seconds late.
- Two programs that use the same pool file within 15 seconds are both listed, each with what it was seen doing, and marked: mergerfs does not say which of them the disk worked for.

## Privacy

The history holds file names. The page and the program answer the administrator only, nothing is sent anywhere, and the history stays in memory until a restart. "Save history" writes one file on the boot device, `/boot/optional/plugins/disk-activity/history.json`; "Delete saved" and removing the plugin delete it.

## Cost

Idle, the program waits for the kernel and reads a few small tables in memory every 10 seconds. While programs work, each reported access costs a few reads of `/proc` and, on a mergerfs pool, one extra open by mergerfs; a busy file is reported only every 10 seconds. The cost under heavy load has not been measured. Memory is bounded by the number of history lines.

## Uninstall

Removing the plugin in MOS stops the watching and deletes the saved history and the settings.

## Tested

In a privileged container on Linux 7.0 with ext4 disks and a mergerfs pool: naming through the pool, a second mount table as a container has, few events for a busy file, writing, listing, unmounting while watched, a disk added to a running pool, and watching again after a remount.

On a MOS 0.6.4 test machine (amd64, virtual disks, a mergerfs pool): installed, a Docker container, a shell and a virtual machine's disk image named with the right disk, no added disk I/O from watching and asking, watching again after a restart, the pool unmounted while watched, and removed.

On a NAS with real disks running MOS 0.6.4, version 0.1.1 with a NonRAID array and a mergerfs pool on it: two disks put to sleep stayed asleep for five minutes while the history was read every 20 seconds. A read then woke one disk, and the program was named.

The page was checked in a browser with made-up data at phone and desktop widths.

Not yet tried: SMB and NFS clients, LXC containers, ZFS, Btrfs, arm64, and the page inside MOS in a browser.

GPL-2.0, see `LICENSE`.
