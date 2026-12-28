#!/bin/sh
# The real kernel and a real mergerfs pool, inside a privileged container: two
# ext4 "disks" on loop files. Each case names who must be seen with which disk.
#   usage: live.sh /path/to/mos-disk-activity
set -u
B=$1
apt-get update -qq >/dev/null && apt-get install -qq -y mergerfs fuse3 e2fsprogs jq attr >/dev/null 2>&1 || exit 1
fails=0
ok() { if sh -c "$2" >/dev/null 2>&1; then echo "ok   $1"; else echo "FAIL $1"; fails=$((fails + 1)); fi; }
for d in 1 2; do
	truncate -s 64M /d$d.img && mkfs.ext4 -q /d$d.img || exit 1
	mkdir -p /var/mergerfs/p/disk$d && mount -o loop,noatime /d$d.img /var/mergerfs/p/disk$d || exit 1
done
mkdir -p /mnt/p /var/mergerfs/p/disk1/a /var/mergerfs/p/disk2/b
dd if=/dev/urandom of=/var/mergerfs/p/disk1/a/one bs=1M count=16 status=none
echo two >/var/mergerfs/p/disk2/b/two
echo three >/var/mergerfs/p/disk2/b/three
pool() { mergerfs -o defaults,allow_other,use_ino,cache.files=off,dropcacheonclose=true,category.create=mspmfs,minfreespace=1M /var/mergerfs/p/disk1:/var/mergerfs/p/disk2 /mnt/p; }
pool || exit 1
sync
mkdir -p /boot/optional/plugins/disk-activity # MOS makes it at install
"$B" start >/dev/null || exit 1
# The lock of a running watcher must stay held, or a second one can start. GOGC=1
# makes Go's garbage collector run often.
"$B" stop >/dev/null
GOGC=1 "$B" daemon 2>/dev/null &
sleep 1
for _ in $(seq 200); do "$B" status >/dev/null; done
sleep 1
ok "control: it runs" "[ -S /run/mos-disk-activity/socket ]"
ok "a second watcher cannot take the lock" "! flock -n /run/mos-disk-activity/lock true"
"$B" stop >/dev/null
wait
"$B" start >/dev/null || exit 1
status() { "$B" status >/s.json; }
# who DISK FILE: the names recorded for a file of a disk
cat >/who.sh <<'E'
who() { jq -r --arg d "/var/mergerfs/p/disk$1" --arg f "$2" '.entries[]|select(.disk==$d and .path==($d+$f))|.who.name' /s.json; }
E

# Each reader stays a moment, as programs do; one that ends at once may be gone
# before it can be named, so the shell that opened the file counts as well as the
# program it started.
sh -c 'exec 3</mnt/p/a/one; head -c 100000 <&3 >/dev/null; sleep 0.3'
# another mount table, as a container has
unshare -m sh -c 'mount --bind /mnt/p/b /opt && exec 3</opt/two && cat <&3 >/dev/null; sleep 0.3'
sleep 4; status
ok "the program that read a/one is head or its shell, on disk 1" ". /who.sh; who 1 /a/one | grep -qxE 'head|sh'"
ok "control: nothing is recorded for a/one on disk 2" ". /who.sh; [ -z \"\$(who 2 /a/one)\" ]"
ok "a bind mount in another mount table is translated to the pool path" "jq -e '.entries[]|select(.via==\"/mnt/p/b/two\" and .disk==\"/var/mergerfs/p/disk2\" and (.who.name==\"cat\" or .who.name==\"sh\"))' /s.json"
ok "control: the file nobody touched is not listed" "! grep -q three /s.json"
ok "the pool disks are listed with pool and slot" "jq -e '.disks[]|select(.point==\"/var/mergerfs/p/disk2\" and .pool==\"p\" and .slot==2 and .error==null)' /s.json"

# A read answered from memory is reported too, although the disk does no work.
reads() { awk -v d="$(basename "$(findmnt -no SOURCE /var/mergerfs/p/disk1)")" '$3 == d {print $4}' /proc/diskstats; }
f=/var/mergerfs/p/disk1/a/one
cat $f >/dev/null
sync
sleep 11 # the kernel is asked again about busy files
"$B" clear >/dev/null
r=$(reads)
sh -c 'exec 3</var/mergerfs/p/disk1/a/one; head -c 4096 <&3 >/dev/null; sleep 0.3'
sleep 4; status
ok "control: the disk did no read for it" "[ -n '$r' ] && [ '$r' = '$(reads)' ]"
ok "a read answered from memory is recorded" "jq -e '.entries[]|select(.path==\"$f\" and (.what/2|floor)%2==1)' /s.json"

# A busy file: 4096 reads must not mean thousands of events.
before=$(jq .events /s.json)
dd if=/mnt/p/a/one of=/dev/null bs=4k status=none
sleep 1; status
n=$(($(jq .events /s.json) - before))
echo "events for 4096 reads: $n"
ok "a busy file costs few events" "[ $n -gt 0 ] && [ $n -lt 100 ]"

# Writing and listing.
sh -c 'exec 3>/mnt/p/new; echo x >&3; sleep 0.3'
ok "control: the new file was made" "[ -s /mnt/p/new ]"
ls /mnt/p/b >/dev/null
sleep 4; status
ok "a new file is recorded as written" "jq -e '.entries[]|select(.via==\"/mnt/p/new\" and (.what/4|floor)%2==1)' /s.json"
ok "a listed folder is recorded" "jq -e '.entries[]|select(.path==\"/var/mergerfs/p/disk2/b\" and (.what/8|floor)%2==1)' /s.json"

# A disk added to the running pool, as MOS's pool functions can: no new mergerfs.
truncate -s 64M /d3.img && mkfs.ext4 -q /d3.img && mkdir /var/mergerfs/p/disk3 && mount -o loop,noatime /d3.img /var/mergerfs/p/disk3
echo added >/var/mergerfs/p/disk3/added
ok "control: the pool takes a new disk while running" "setfattr -n user.mergerfs.branches -v '+>/var/mergerfs/p/disk3' /mnt/p/.mergerfs && [ -s /mnt/p/added ]"
sleep 12
sh -c 'exec 3</mnt/p/added; cat <&3 >/dev/null; sleep 0.3'
sleep 4; status
ok "the added disk is named, without a restart" "jq -e '.entries[]|select(.via==\"/mnt/p/added\" and .disk==\"/var/mergerfs/p/disk3\")' /s.json"

"$B" save >/dev/null
ok "saved, readable by root only" "[ \$(stat -c %a /boot/optional/plugins/disk-activity/history.json) = 600 ]"
ok "the socket is for root only" "[ \$(stat -c %a /run/mos-disk-activity/socket) = 600 ]"
# Unmounting must not be held up: MOS stops its pools with this running.
sleep 11
dd if=/mnt/p/a/one of=/dev/null bs=4k count=10 status=none
ok "the pool and its disks unmount while watched" "umount /mnt/p && umount /var/mergerfs/p/disk1 /var/mergerfs/p/disk2 /var/mergerfs/p/disk3"
mount -o loop,noatime /d1.img /var/mergerfs/p/disk1 && mount -o loop,noatime /d2.img /var/mergerfs/p/disk2 && pool
sleep 12
sh -c 'exec 3</mnt/p/b/three; cat <&3 >/dev/null; sleep 0.3'
sleep 4; status
ok "disks mounted again are watched again" "jq -e '.entries[]|select(.via==\"/mnt/p/b/three\" and (.who.name==\"cat\" or .who.name==\"sh\"))' /s.json"
cat /var/mergerfs/p/disk2/b/three >/dev/null
"$B" stop >/dev/null
ok "stopped" "[ ! -e /run/mos-disk-activity/socket ]"
"$B" remove >/dev/null
ok "remove deletes the saved history" "[ ! -e /boot/optional/plugins/disk-activity/history.json ]"
umount /mnt/p && umount /var/mergerfs/p/disk1 /var/mergerfs/p/disk2
echo "failures: $fails"
[ "$fails" = 0 ] || { jq -c '.entries[]|[.who.name,.path,.via,.what]' /s.json; jq -c .disks /s.json; exit 1; }
