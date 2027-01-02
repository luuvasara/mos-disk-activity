// What the page shows, worked out from the program's status and MOS's pools.

export const states = {
  asleep: { label: 'asleep', color: 'success', help: 'MOS says this disk is in standby: its motor is stopped.' },
  awake: { label: 'awake', color: 'warning', help: 'MOS says this disk is active. SSDs and NVMe drives are always shown as awake.' },
  unknown: {
    label: 'state unknown',
    color: undefined,
    help: 'MOS does not know whether this disk sleeps, ex. an array device (/dev/nmd1p1), which it always reports as active, or a disk that is not part of a pool.',
  },
};

export function power(device) {
  if (!device || /^\/dev\/n?md/.test(device.device || '')) return 'unknown';
  if (device.powerStatus === 'standby') return 'asleep';
  return device.powerStatus === 'active' ? 'awake' : 'unknown';
}

// A file system over several disks is awake when one of them is.
function together(devices) {
  const all = devices.map(power);
  if (all.includes('awake')) return 'awake';
  return all.length && all.every((s) => s === 'asleep') ? 'asleep' : 'unknown';
}

export function label(disk) {
  if (!disk.pool) return disk.point;
  if (!disk.slot) return disk.pool;
  return `${disk.pool}, ${disk.parity ? 'parity' : 'disk'} ${disk.slot}`;
}

// One row per watched disk, and one per parity disk MOS knows: a parity disk
// holds no files, so nothing is ever named for it.
export function rows(status, pools) {
  const byName = new Map((pools || []).map((p) => [p.name, p]));
  const out = [];
  for (const d of status.disks || []) {
    if (d.kind !== 'disk') continue;
    const pool = byName.get(d.pool);
    let devices = pool?.data_devices || [];
    if (d.parity) devices = pool?.parity_devices || [];
    if (d.slot) devices = devices.filter((x) => Number(x.slot) === d.slot);
    // The program counts only the device that is mounted.
    const unmeasured = d.io_unmeasured || (d.fstype === 'btrfs' && devices.length > 1
      ? 'This btrfs file system is spread over several disks and only one of them would be counted, so its disk I/O is not shown. File accesses are listed as usual.'
      : '');
    out.push({
      key: d.point,
      name: label(d),
      point: d.point,
      device: devices.map((x) => x.device).join(' ') || d.device || '',
      state: together(devices),
      lastEvent: d.last_event,
      lastIO: unmeasured ? undefined : d.last_io,
      unnamed: unmeasured ? undefined : d.unnamed_io,
      unmeasured,
      error: d.error,
      users: users(status.entries, d.point),
    });
  }
  for (const pool of pools || []) {
    for (const x of pool.parity_devices || []) {
      if (out.some((r) => r.device === x.device)) continue;
      out.push({ key: `${pool.name} ${x.device}`, name: `${pool.name}, parity ${x.slot}`, device: x.device, state: power(x), parity: true, users: [] });
    }
  }
  return out;
}

const kinds = { container: 'container', lxc: 'LXC container', vm: 'virtual machine', program: 'program', pool: 'pool', gone: '' };

export function who(actor) {
  const kind = kinds[actor.kind] ?? actor.kind;
  const name = kind ? `${kind} ${actor.name}` : actor.name;
  const extra = [actor.program && actor.program !== actor.name ? actor.program : '', actor.note || ''].filter(Boolean);
  return extra.length ? `${name} (${extra.join('; ')})` : name;
}

export function what(bits) {
  const out = ['opened', 'read', 'wrote', 'listed'].filter((_, i) => bits & (1 << i));
  // "opened" says nothing more once something was done with the file.
  return (out.length > 1 ? out.filter((w) => w !== 'opened') : out).join(', ');
}

// The latest users of one disk, one line each.
export function users(entries, disk, most = 3) {
  const seen = [];
  for (const e of entries || []) {
    if (e.disk !== disk) continue;
    const name = who(e.who);
    if (!seen.includes(name)) seen.push(name);
    if (seen.length === most) break;
  }
  return seen;
}

export function ago(time, now) {
  if (!time) return 'not yet';
  const s = Math.max(0, Math.round((now - new Date(time).getTime()) / 1000));
  if (s < 90) return `${s} s ago`;
  if (s < 5400) return `${Math.round(s / 60)} min ago`;
  if (s < 129600) return `${Math.round(s / 3600)} h ago`;
  return `${Math.round(s / 86400)} days ago`;
}

// The kernel queues one notice for a loss, however many it dropped (fanotify(7)).
export const lostText = (n) =>
  `Notices from the kernel were lost (${n} ${n === 1 ? 'time' : 'times'}), ex. because more happened at once than could be read during a large copy. The kernel does not say how many, so the list and its counts are incomplete.`;

export const history = (value) => {
  const n = Math.round(Number(value));
  return value === '' || value === null || value === undefined || !n ? 1000 : Math.min(Math.max(n, 100), 5000);
};
