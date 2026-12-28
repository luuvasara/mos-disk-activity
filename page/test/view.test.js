import assert from 'node:assert/strict';
import test from 'node:test';
import { ago, history, power, rows, users, what, who } from '../src/view.js';

const status = {
  disks: [
    { point: '/mnt/p', kind: 'pool', pool: 'p' },
    { point: '/var/mergerfs/p/disk1', kind: 'disk', pool: 'p', slot: 1 },
    { point: '/var/mergerfs/p/disk2', kind: 'disk', pool: 'p', slot: 2 },
    { point: '/mnt/fast', kind: 'disk', pool: 'fast' },
  ],
  entries: [
    { disk: '/var/mergerfs/p/disk2', who: { kind: 'container', name: 'plex', program: 'Plex' } },
    { disk: '/var/mergerfs/p/disk2', who: { kind: 'container', name: 'plex', program: 'Plex' } },
    { disk: '/var/mergerfs/p/disk2', who: { kind: 'vm', name: 'win11' } },
  ],
};
const pools = [
  {
    name: 'p',
    data_devices: [{ slot: 1, device: '/dev/sda1', powerStatus: 'standby' }, { slot: 2, device: '/dev/sdb1', powerStatus: 'active' }],
    parity_devices: [{ slot: 1, device: '/dev/sdc1', powerStatus: 'standby' }],
  },
  { name: 'fast', data_devices: [{ slot: 1, device: '/dev/sdd1', powerStatus: 'standby' }, { slot: 2, device: '/dev/sde1', powerStatus: 'active' }] },
];

test('a row per disk with its own state, and one per parity disk', () => {
  const r = rows(status, pools);
  assert.deepEqual(r.map((x) => [x.name, x.state]), [
    ['p, disk 1', 'asleep'],
    ['p, disk 2', 'awake'],
    ['fast', 'awake'],
    ['p, parity 1', 'asleep'],
  ]);
  assert.deepEqual(r[1].users, ['container plex (Plex)', 'virtual machine win11']);
  // Control: the sleeping disk was used by nobody.
  assert.deepEqual(r[0].users, []);
});

test('without MOS pool data nothing claims to be asleep', () => {
  for (const r of rows(status, undefined)) assert.equal(r.state, 'unknown');
  assert.equal(power({ device: '/dev/nmd1p1', powerStatus: 'active' }), 'unknown');
});

test('words', () => {
  assert.equal(what(1), 'opened');
  assert.equal(what(3), 'read');
  assert.equal(what(1 | 2 | 4), 'read, wrote');
  assert.equal(who({ kind: 'gone', name: 'a program that had already ended' }), 'a program that had already ended');
  assert.equal(who({ kind: 'program', name: 'smbd', program: 'smbd', note: 'SMB' }), 'program smbd (SMB)');
  assert.equal(users([], '/x').length, 0);
  assert.equal(ago(undefined, 0), 'not yet');
  assert.equal(ago('2026-01-01T00:00:00Z', Date.parse('2026-01-01T00:10:00Z')), '10 min ago');
});

test('history size field', () => {
  for (const empty of ['', null, undefined, 'x']) assert.equal(history(empty), 1000);
  assert.equal(history(1), 100);
  assert.equal(history(9999999), 5000);
  assert.equal(history('2500'), 2500);
});
