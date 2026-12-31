// The calls the page makes. All of them are MOS's own API with the signed-in admin's token.
async function call(path, body) {
  const res = await fetch(`/api/v1${path}`, {
    method: body === undefined ? 'GET' : 'POST',
    headers: { Authorization: `Bearer ${localStorage.getItem('authToken')}`, 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const data = await res.json();
  if (!res.ok) throw new Error(data.error || res.statusText);
  return data;
}

// Runs a command of mos-disk-activity and returns its JSON answer.
export async function activity(command) {
  const answer = await call('/mos/plugins/query', { command: 'mos-disk-activity', args: [command], timeout: 30, parse_json: true });
  if (answer.timed_out) throw new Error('No answer within 30 seconds.');
  const out = answer.output;
  if (out && typeof out === 'object') {
    if (out.error) throw new Error(out.error);
    return out;
  }
  throw new Error(String(out || 'The program gave no answer.').slice(0, 500));
}

// MOS's own list of pools, with the power state of each disk. MOS asks the disks
// with "smartctl -n standby", which leaves a sleeping disk asleep.
export const getPools = () => call('/pools');
// A plugin whose settings were never saved has no file: the page then shows the defaults.
export const getSettings = () => call('/mos/plugins/settings/disk-activity').catch((e) => {
  if (/^Settings not found/.test(e.message)) return {};
  throw e;
});
export const saveSettings = (settings) => call('/mos/plugins/settings/disk-activity', settings);
