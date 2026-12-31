<template>
  <v-container class="pa-0">
    <v-alert v-if="error" type="error" variant="tonal" class="mb-4">{{ error }}</v-alert>

    <v-card class="mb-4">
      <v-card-title class="text-wrap">
        Disk activity
        <Help text="Names who uses the files on your pools and disks, so you can see what keeps a disk from sleeping, ex. a container that reads its database every minute. It only listens to the kernel and never looks at a disk itself." />
      </v-card-title>
      <v-card-text>
        <p class="mb-2">{{ state }}</p>
        <p class="text-caption">
          File names are private: they are shown to the administrator only, stay on this server and are kept in memory
          until the server restarts, unless you save them.
        </p>
      </v-card-text>
      <v-card-text class="pt-0">
        <div class="row">
          <label class="name" for="s-watching">Watching</label>
          <div class="control">
            <v-switch
              id="s-watching" :model-value="status.running" :disabled="!loaded || !ready || busy" color="primary" hide-details
              density="compact" aria-describedby="s-watching-note" @update:model-value="enable"
            />
            <p id="s-watching-note" class="note">
              {{ !loaded ? 'Not known yet.' : status.running ? 'On: uses of files are recorded.' : 'Off: nothing is recorded, also after a restart.' }}
              Default: on.
            </p>
          </div>
        </div>
        <div class="row">
          <label class="name" for="s-history">Lines of history kept</label>
          <div class="control">
            <v-text-field
              id="s-history" v-model="size" type="number" placeholder="1000" variant="outlined" density="compact"
              hide-details :disabled="!ready || busy" aria-describedby="s-history-note" @change="resize"
            />
            <p id="s-history-note" class="note">
              {{ ready ? '' : 'Off until the saved settings have been read from the server, so that they are not written over.' }}
              100 to 5000, default 1000, ex. 3000 on a busy server. One line is one user of one file; the oldest are
              dropped. Applies at once.
            </p>
          </div>
        </div>
      </v-card-text>
      <v-card-actions class="flex-wrap">
        <v-btn :disabled="busy || !status.running || !status.entries.length" @click="act('save')">Save history</v-btn>
        <Help text="Writes the history to the boot device, /boot/optional/plugins/disk-activity/history.json, readable by root only. It is read back when watching starts. Saving again replaces it. Off while not watching or with nothing to save." />
        <v-btn :disabled="busy || !status.saved_at" @click="act('forget')">Delete saved</v-btn>
        <Help :text="status.saved_at ? `Deletes the copy saved ${ago(status.saved_at, now)}.` : 'Off: nothing has been saved.'" />
        <v-btn :disabled="busy || !status.running" @click="act('clear')">Clear</v-btn>
        <Help text="Empties the history in memory. A saved copy stays. Off while not watching." />
      </v-card-actions>
    </v-card>

    <v-alert v-if="status.lost" type="warning" variant="tonal" class="mb-4">
      {{ status.lost }} notices from the kernel were lost, because more happened at once than could be read, ex. during a
      large copy. Some uses are missing from the list.
    </v-alert>

    <v-card v-for="r in disks" :key="r.key" class="mb-2" variant="outlined">
      <v-card-text class="text-break">
        <div class="d-flex flex-wrap align-center ga-2 mb-1">
          <strong>{{ r.name }}</strong>
          <span class="text-caption">{{ r.device }}</span>
          <v-chip size="small" :color="states[r.state].color">{{ states[r.state].label }}</v-chip>
          <Help :text="states[r.state].help" />
        </div>
        <div v-if="r.parity" class="text-caption">A parity disk holds no files. It works when the array writes, checks or syncs.</div>
        <template v-else>
          <div>Last used by: {{ r.users.join(', ') || 'nobody seen' }}</div>
          <div class="text-caption">
            File access: {{ ago(r.lastEvent, now) }}. Disk I/O: {{ ago(r.lastIO, now) }}
            <Help text="Disk I/O is the kernel's count of reads and writes. It can be later than the last file access, because written data reaches the disk up to about 30 seconds after the program wrote it." />
          </div>
          <div v-if="r.unnamed" class="text-caption">
            I/O with no file access near it: {{ ago(r.unnamed, now) }}
            <Help text="The disk worked and no program touched a file, ex. the file system's own housekeeping, a scrub, a parity sync, or a program that only asked for a file's size or date, which the kernel does not report." />
          </div>
        </template>
        <v-alert v-if="r.error" type="warning" variant="tonal" density="compact">{{ r.error }}</v-alert>
      </v-card-text>
    </v-card>
    <v-alert v-for="p in unmatched" :key="p.point" type="warning" variant="tonal" class="mb-2">{{ p.point }}: {{ p.error }}</v-alert>

    <v-card class="mt-4">
      <v-card-title class="text-wrap">History</v-card-title>
      <v-card-text>
        <v-select v-model="only" :items="choices" label="Disk" density="compact" style="max-width: 28rem" hide-details class="mb-3" />
        <p v-if="!shown.length">Nothing yet. A line appears when a program opens, reads, writes or lists something on a disk.</p>
        <div v-for="(e, i) in shown" :key="i" class="mb-3 text-break">
          <div><strong>{{ who(e.who) }}</strong> {{ what(e.what) }}</div>
          <div><code>{{ e.via || e.path }}</code></div>
          <div class="text-caption">
            {{ names[e.disk] || e.disk }}, {{ new Date(e.last).toLocaleString() }} ({{ ago(e.last, now) }}), {{ e.count }} {{ e.count === 1 ? 'time' : 'times' }}
            <span v-if="e.inside">, path inside a private mount</span>
            <span v-if="e.shared">, other programs used this file too: which of them the disk worked for is not known</span>
          </div>
        </div>
        <p v-if="matching > shown.length" class="text-caption">The newest {{ shown.length }} of {{ matching }} lines are shown.</p>
        <p class="text-caption mt-3">
          Not seen: asking only for a file's size or date, deleting and renaming, changes of owner or mode, and what a
          program reads through memory mapping after opening. A read answered from memory is listed too, although the
          disk did no work for it. A network client is named as the file server program (SMB shows its address, NFS does not). A virtual
          machine is named, not the program inside it, and a disk handed to it whole shows only as disk I/O.
        </p>
      </v-card-text>
    </v-card>
  </v-container>
</template>

<script setup>
import { computed, onMounted, onUnmounted, ref } from 'vue';
import { activity, getPools, getSettings, saveSettings } from './api.js';
import Help from './Help.vue';
import { ago, history, label, rows, states, what, who } from './view.js';

const status = ref({ running: false, disks: [], entries: [] });
const pools = ref([]);
const ready = ref(false); // the saved settings have been read
const size = ref(1000);
const only = ref('');
const error = ref('');
const busy = ref(false);
const loaded = ref(false);
const now = ref(Date.now());

const state = computed(() => {
  if (!loaded.value) return 'Asking the server whether it is watching.';
  return status.value.running
    ? `Watching since ${new Date(status.value.since).toLocaleString()}, ${status.value.events} file accesses seen.`
    : 'Not watching. The list below is the saved copy, if there is one.';
});
const disks = computed(() => rows(status.value, pools.value));
const unmatched = computed(() => status.value.disks.filter((d) => d.kind === 'pool' && d.error));
const names = computed(() => Object.fromEntries(status.value.disks.map((d) => [d.point, label(d)])));
const choices = computed(() => [{ title: 'All disks', value: '' }, ...disks.value.filter((r) => r.point).map((r) => ({ title: r.name, value: r.point }))]);
const filtered = computed(() => status.value.entries.filter((e) => !only.value || e.disk === only.value));
const matching = computed(() => filtered.value.length);
const shown = computed(() => filtered.value.slice(0, 200));

let timer;
let ticks = 0;
let gone = false;

async function guard(work) {
  try {
    await work();
    error.value = '';
  } catch (e) {
    error.value = e.message;
  }
}

// Answers can arrive out of order: one asked for earlier never replaces a later one.
let asked = 0;
let applied = 0;

const load = async () => {
  const n = ++asked;
  const s = await activity('status').catch((e) => {
    // Disk states from before are not shown beside a list that is not fresh.
    pools.value = [];
    ticks = 0;
    throw e;
  });
  if (n < applied) return;
  applied = n;
  status.value = { ...s, disks: s.disks || [], entries: s.entries || [] };
  now.value = Date.now();
  loaded.value = true;
};

const readSettings = async () => ({ enabled: true, history: 1000, ...(await getSettings()) });

const showSettings = async () => {
  size.value = (await readSettings()).history;
  ready.value = true;
};

// Saves one setting. The others are read just before, so that they stay as they are.
const change = async (part) => saveSettings({ ...(await readSettings()), ...part });

// One request at a time, and none while the page is not looked at.
async function poll() {
  if (!document.hidden && !busy.value) {
    await guard(async () => {
      await load();
      // Without a fresh answer no disk is called asleep or awake.
      if (ticks++ % 6 === 0) {
        pools.value = await getPools().catch((e) => {
          pools.value = [];
          ticks = 0;
          throw e;
        });
      }
      if (!ready.value) await showSettings();
    });
  }
  if (!gone) timer = setTimeout(poll, 5000);
}

async function act(command) {
  busy.value = true;
  await guard(async () => {
    await activity(command);
    await load();
  });
  busy.value = false;
}

async function enable(on) {
  busy.value = true;
  await guard(async () => {
    await change({ enabled: on });
    await activity(on ? 'start' : 'stop');
    await load();
  });
  busy.value = false;
}

async function resize() {
  size.value = history(size.value);
  busy.value = true;
  await guard(async () => {
    await change({ history: size.value });
    await activity('reload');
    await load();
  });
  busy.value = false;
}

onMounted(async () => {
  await guard(showSettings);
  poll();
});
onUnmounted(() => {
  gone = true;
  clearTimeout(timer);
});
</script>

<style scoped>
/* Text in a tinted box or chip: the tint, border and icon carry the colour, the words are read like any other. */
:deep(.v-alert--variant-tonal .v-alert__content), :deep(.v-chip--variant-tonal .v-chip__content) { color: rgb(var(--v-theme-on-surface)); }
/* One setting a line: name left, field right, the explanation under the field. */
.row {
  display: grid;
  grid-template-columns: minmax(0, 19rem) minmax(0, 1fr);
  gap: 4px 24px;
  max-width: 62rem;
  padding: 10px 0;
  border-bottom: 1px solid color-mix(in srgb, rgb(var(--v-theme-on-surface)) 14%, rgb(var(--v-theme-surface)));
}
.name { font-size: 0.875rem; font-weight: 500; line-height: 1.35; padding-top: 11px; overflow-wrap: anywhere; }
.control { min-width: 0; }
.control > .v-input { max-width: 9rem; }
.note {
  font-size: 0.8125rem;
  line-height: 1.45;
  margin-top: 4px;
  max-width: 36rem;
  overflow-wrap: anywhere;
  color: color-mix(in srgb, rgb(var(--v-theme-on-surface)) 74%, rgb(var(--v-theme-surface)));
}
@media (max-width: 960px) {
  .row { grid-template-columns: minmax(0, 1fr); gap: 2px; }
  .name { padding-top: 0; }
}
</style>
