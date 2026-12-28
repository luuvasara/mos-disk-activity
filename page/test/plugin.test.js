// The script of Plugin.vue, run without a browser: Vue's and the page's calls are stood in for.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import test from 'node:test';
import * as view from '../src/view.js';

function page(api) {
  const script = readFileSync(new URL('../src/Plugin.vue', import.meta.url), 'utf8')
    .split('<script setup>')[1].split('</script>')[0].replace(/^import .*$/gm, '');
  const mounted = [];
  const given = {
    ref: (value) => ({ value }),
    computed: (get) => ({ get value() { return get(); } }),
    onMounted: (f) => mounted.push(f),
    onUnmounted: () => {},
    document: { hidden: false },
    setTimeout: () => 0,
    clearTimeout: () => {},
    getPools: async () => [],
    ...view,
    ...api,
  };
  const make = new Function(...Object.keys(given), `${script}\nreturn { enable, resize, act, poll, status, size };`);
  return { ...make(...Object.values(given)), mount: () => Promise.all(mounted.map((f) => f())) };
}

const answer = (entries = []) => ({ running: true, disks: [], entries });

test('settings that were not read are never written over', async () => {
  const saved = [];
  const p = page({
    activity: async () => answer(),
    getSettings: async () => { throw new Error('no answer'); },
    saveSettings: async (s) => saved.push(s),
  });
  await p.mount();
  p.size.value = 3000;
  await p.resize();
  await p.enable(false);
  assert.deepEqual(saved, []);
});

test('a change keeps the saved value of the other setting', async () => {
  const saved = [];
  let calls = 0;
  const p = page({
    activity: async () => answer(),
    // The first read fails, as when the server is just starting.
    getSettings: async () => {
      if (calls++ === 0) throw new Error('no answer');
      return { enabled: false, history: 2000 };
    },
    saveSettings: async (s) => saved.push(s),
  });
  await p.mount();
  await p.poll();
  p.size.value = 3000;
  await p.resize();
  assert.deepEqual(saved, [{ enabled: false, history: 3000 }]);
});

test('an older status answer does not replace a newer one', async () => {
  const waiting = [];
  const p = page({
    activity: (command) => (command === 'status' ? new Promise((done) => waiting.push(done)) : Promise.resolve({})),
    getSettings: async () => ({}),
    saveSettings: async () => {},
  });
  const polling = p.poll(); // asked before Clear
  const clearing = p.act('clear');
  await new Promise((done) => setImmediate(done));
  assert.equal(waiting.length, 2);
  waiting[1](answer());
  await clearing;
  waiting[0](answer([{ path: '/old' }]));
  await polling;
  assert.deepEqual(p.status.value.entries, []);
});
