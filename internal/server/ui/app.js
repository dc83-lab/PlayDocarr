// PlayDocarr web page. A thin client of the HTTP API (/api/v1): it can
// do nothing the API does not offer. No build step, no dependencies.
'use strict';
const $ = s => document.querySelector(s);
const esc = s => String(s ?? '').replace(/[&<>"']/g, c => ({'&':'&amp;','<':'&lt;','>':'&gt;','"':'&quot;',"'":'&#39;'}[c]));
const gb = b => b > 0 && b < 5e7 ? Math.ceil(b / 1e6) + ' MB' : b ? (b / 1e9).toFixed(b > 1e10 ? 0 : 1) + ' GB' : '0 GB';
// Dates without seconds; the year only when it is not this one.
const when = t => {
  if (!t) return '';
  const d = new Date(t); if (isNaN(d)) return '';
  const o = {day: 'numeric', month: 'short', hour: '2-digit', minute: '2-digit'};
  if (d.getFullYear() !== new Date().getFullYear()) o.year = 'numeric';
  return d.toLocaleString(undefined, o);
};
const mins = s => s ? Math.max(1, Math.round(s / 60)) + ' min' : '';
const plural = (n, one, many) => n + ' ' + (n === 1 ? one : (many || one + 's'));
// The project page: the one place the page links to the code and its docs.
const PROJECT = 'https://github.com/dc83-lab/playdocarr';
const store = {
  get(k) { try { return localStorage.getItem(k) || '' } catch (e) { return (this.m || {})[k] || '' } },
  set(k, v) { this.m = Object.assign(this.m || {}, {[k]: v}); try { localStorage.setItem(k, v) } catch (e) {} },
  del(k) { if (this.m) delete this.m[k]; try { localStorage.removeItem(k) } catch (e) {} },
};

// ---- API -------------------------------------------------------------------
// The page signs in once (POST /session: the setup code from the log or a
// token) and then rides on an HttpOnly session cookie; it never keeps a token.
// Every write carries the session's CSRF token, which only the /session
// answers hand out. On loopback without a token the server needs no sign-in.
let csrf = '';
let session = null; // the last /session answer
let signInWaiters = [];
function signedIn(s) {
  session = s || null; csrf = (s && s.csrf_token) || '';
  $('#logout').classList.toggle('hide', !(s && s.via === 'session'));
}
async function sessionCall(method, body) {
  const h = {'X-DPD-Client': 'web'};
  if (body !== undefined) h['Content-Type'] = 'application/json';
  if (csrf && method !== 'GET') h['X-DPD-CSRF'] = csrf;
  const r = await fetch('/api/v1/session', {method, headers: h, credentials: 'same-origin', body: body === undefined ? undefined : JSON.stringify(body)});
  let j = {}; try { j = await r.json() } catch (e) {}
  return {ok: r.ok, status: r.status, j};
}
async function refreshSession() {
  try { const a = await sessionCall('GET'); if (a.ok) signedIn(a.j); } catch (e) {}
}
// askSignIn shows what this server needs: the owner account's set-up while it is open (the first
// visit), its name and password once it exists, or else the setup code or a token.
let useToken = false, signInInstead = false;
async function askSignIn(why) {
  await refreshSession();
  const setup = !!(session && session.account_setup_open) && !signInInstead, acct = !!(session && session.account_exists);
  const tokenMode = useToken || (!setup && !acct);
  document.body.classList.add('onb');
  $('#acctcard').classList.toggle('hide', !setup || useToken);
  $('#tokcard').classList.toggle('hide', setup && !useToken);
  $('#signinpw').classList.toggle('hide', tokenMode);
  $('#signintok').classList.toggle('hide', !tokenMode);
  $('#signinnoacct').classList.toggle('hide', !(tokenMode && !useToken && !acct && !setup));
  $('#signincode').classList.toggle('hide', !(session && session.setup_code_waiting));
  $('#signinmsg').textContent = setup && !useToken ? '' : (why || '');
  (setup && !useToken ? $('#acctname') : tokenMode ? $('#tok') : $('#signname')).focus();
  return new Promise(res => signInWaiters.push(res));
}
$('#usetoken').onclick = ev => { ev.preventDefault(); useToken = true; askSignIn(''); };
// While the set-up is open (PLAYDOCARR_ACCOUNT_SETUP=on), an owner who already has an account or a token signs in instead.
$('#signinstead').onclick = ev => { ev.preventDefault(); signInInstead = true; askSignIn(''); };
// A sign-in answered: the forms go, the waiting calls go on.
function signInDone(j) {
  signedIn(j);
  $('#tokcard').classList.add('hide'); $('#acctcard').classList.add('hide');
  document.body.classList.toggle('onb', /^#\/setup/.test(location.hash));
  const w = signInWaiters; signInWaiters = []; w.forEach(f => f());
  // The session may carry another role. Before the first draw loadBase asks
  // itself; later, redraw only when the role changed.
  if (!booted || (j.role === S.me.role && j.name === S.me.name)) return;
  S.me = {name: j.name, role: j.role}; document.body.dataset.role = S.me.role || ''; route();
}
async function postSignIn(body, btn, msg) {
  btn.disabled = true;
  let a;
  try { a = await sessionCall('POST', body); } catch (e) { a = {ok: false, j: {message: 'The server does not answer.'}}; }
  btn.disabled = false;
  if (!a.ok) { msg.textContent = a.j.message || ('HTTP ' + a.status); return null; }
  msg.textContent = '';
  return a.j;
}
$('#acctcard').onsubmit = async ev => {
  ev.preventDefault();
  const name = $('#acctname').value.trim(), pw = $('#acctpw').value, pw2 = $('#acctpw2').value, msg = $('#acctmsg');
  if (!name) { msg.textContent = 'Choose a name.'; return; }
  if ([...pw].length < 8) { msg.textContent = 'The password needs 8 characters or more.'; return; }
  if (pw !== pw2) { msg.textContent = 'The two passwords differ.'; return; }
  const j = await postSignIn({name, password: pw, create: true}, $('#acctsave'), msg);
  if (!j) { if (/closed/.test(msg.textContent)) askSignIn(msg.textContent); return; }
  $('#acctpw').value = ''; $('#acctpw2').value = '';
  signInDone(j);
};
$('#tokcard').onsubmit = async ev => {
  ev.preventDefault();
  const msg = $('#signinmsg');
  if (!$('#signintok').classList.contains('hide')) {
    const secret = $('#tok').value.trim();
    if (!secret) { msg.textContent = 'Enter the setup code or a token.'; return; }
    const j = await postSignIn({secret}, $('#toksave'), msg);
    if (!j) return;
    $('#tok').value = ''; useToken = false;
    signInDone(j);
    return;
  }
  const name = $('#signname').value.trim(), password = $('#signpw').value;
  if (!name || !password) { msg.textContent = 'Enter your name and password.'; return; }
  const j = await postSignIn({name, password}, $('#pwsave'), msg);
  if (!j) return;
  $('#signpw').value = '';
  signInDone(j);
};
// Log out reloads only once the server ended the session (or there was none); a token replaced by
// another tab's sign-in is fetched once and the call repeated, as api() does.
$('#logout').onclick = async () => {
  let a;
  try {
    a = await sessionCall('DELETE');
    if (a.status === 403 && a.j.error === 'csrf_failed') { await refreshSession(); a = await sessionCall('DELETE'); }
  } catch (e) { a = {ok: false, j: {message: 'The server does not answer.'}}; }
  if (!a.ok && a.status !== 401) { alertCard(new Error('Not logged out: ' + (a.j.message || ('HTTP ' + a.status)))); return; }
  signedIn(null); location.hash = '#/'; location.reload();
};
let booted = false; // set once the first draw after loadBase is done
async function api(path, opt = {}) {
  const h = Object.assign({}, opt.headers);
  if (opt.json !== undefined) { h['Content-Type'] = 'application/json'; opt = Object.assign({}, opt, {body: JSON.stringify(opt.json)}); }
  h['X-DPD-Client'] = 'web';
  const method = (opt.method || 'GET').toUpperCase();
  if (csrf && method !== 'GET' && method !== 'HEAD') h['X-DPD-CSRF'] = csrf;
  const r = await fetch('/api/v1' + path, Object.assign({}, opt, {headers: h, credentials: 'same-origin'}));
  let j = {}; try { j = await r.json() } catch (e) {}
  if (r.status === 401) { await askSignIn(j.message); return api(path, opt); }
  // A session opened in another tab replaced this page's CSRF token: ask once.
  if (r.status === 403 && j.error === 'csrf_failed' && !opt.csrfRetried) {
    await refreshSession(); return api(path, Object.assign({}, opt, {csrfRetried: true}));
  }
  if (!r.ok) {
    const e = new Error(Array.isArray(j.fields) ? labelFields(j.message || '', j.fields) : (j.message || ('HTTP ' + r.status)));
    e.code = j.error; e.status = r.status; e.fields = j.fields; throw e;
  }
  return j;
}
// A settings answer names a wrong field by its API name (nightly_rewrite_limit_bytes, window.start);
// the page names it by the label the form shows. The API keeps its field names.
const FIELD_LABEL = {
  window: 'Fix hours', 'window.start': 'Fix hours: from', 'window.end': 'Fix hours: to', blackouts: 'Breaks',
  nightly_rewrite_limit_bytes: 'Rewrite at most, per night', scratch_reserve_factor: 'Free space to keep for temporary copies',
  library_free_floor_bytes: 'Keep at least this much free on the library disk', 'lossless_consent.at': 'Consent', 'lossless_consent.note': 'Note',
  preset: 'What happens to the original of a fixed film', floor_bytes: 'Free space that must remain after a fix',
  label: 'Name suffix of a side-by-side copy', shared_path: 'Does a torrent client seed straight from these files?',
  retention_days: 'Undone and left-over copies are deleted after', choice: 'What happens to the original of a fixed film',
  keep_original_days: 'Keep the original for undo', replace_when: 'When to replace', mcp_allowed_origins: 'Web pages allowed to call /mcp',
  events: 'What to send', external_base_url: 'Address of this page, for links in messages',
  'webhook.shape': 'Receiver', 'webhook.url': 'Webhook address', 'webhook.header_name': 'Extra header name',
  'webhook.ntfy_topic': 'ntfy topic', 'webhook.gotify_token': 'Gotify application token', 'webhook.gotify_priority': 'Gotify priority',
  'webhook.clear': 'Webhook', 'telegram.token': 'Bot token from @BotFather', 'telegram.clear': 'Telegram',
};
// blackouts[1].start → "Break 2: from"; an unknown field keeps its API name.
function fieldName(f) {
  const m = /^blackouts\[(\d+)\](?:\.(start|end|days))?$/.exec(f);
  if (m) return `Break ${+m[1] + 1}` + (m[2] ? ': ' + {start: 'from', end: 'to', days: 'days'}[m[2]] : '');
  return FIELD_LABEL[f] || f;
}
// The message with each named field's API name replaced by its label (longest name first, whole names only).
function labelFields(msg, fields) {
  const lit = s => s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
  for (const f of [...fields].sort((a, b) => b.length - a.length)) {
    msg = msg.replace(new RegExp(`(^|[^\\w.\\[\\]])${lit(f)}(?![\\w.\\[])`, 'g'), (_, pre) => pre + fieldName(f));
  }
  return msg;
}
// A page from before sign-in kept a token in this browser: trade it for a
// session once and forget it.
async function bootSession() {
  const old = store.get('dpd_token');
  if (old) {
    store.del('dpd_token');
    try { const a = await sessionCall('POST', {secret: old}); if (a.ok) signedIn(a.j); } catch (e) {}
  }
  if (!session) await refreshSession();
}

// ---- Words -------------------------------------------------------------------
const VERDICT = {
  will_not_direct_play: ['bad', 'Will not play directly', 'The media server would have to transcode it on this device.'],
  plays_with_reduced_quality: ['warn', 'Plays, reduced quality', 'Plays directly, but something is lost on the way (for example Dolby Vision falls back to HDR10).'],
  unknown: ['unk', 'Not known yet', 'Nobody has checked whether this device plays it, or two sources disagree. Never changed on disk.'],
  direct_play_expected: ['ok', 'Plays directly', 'Nothing to do.'],
};
const REMEDY = {
  advice: ['', 'No conversion needed', 'A setting or another player fixes it; nothing is converted.'],
  lossless: ['ok', 'Lossless fix', 'A copy your device can play — same picture and sound, checked frame by frame.'],
  needs_analysis: ['', 'Fix depends on file analysis', 'Only reading the file tells whether the fix is lossless.'],
  lossy_needs_approval: ['warn', 'Lossy — needs your approval', 'The only fix loses something; it never runs without your approval.'],
  report_only: ['', 'No safe automatic fix yet', 'Reported only.'],
  // The server marks a finding additive only while it offers the added audio track for it (the
  // switch is on, the library is approved, the file can take it); otherwise it is report only.
  additive: ['ok', 'Adds an audio track', 'A copy with every original stream unchanged and one newly encoded compatible audio track; you approved this library for it.'],
};
const remKey = r => r;
// The fix a fix record ran (its remedy), in plain words, and what its copy keeps.
const FIXNAME = {
  hdr10plus_to_hdr10: ['HDR10+ to HDR10', 'The picture is unchanged, bit for bit; only the HDR10+ dynamic metadata is dropped and the HDR10 static metadata stays.'],
  dv_p7_mel_to_p81: ['Dolby Vision profile 7 to 8.1', 'The base picture is unchanged, bit for bit; the minimal enhancement layer carries no picture data.'],
  dv_p7_fel_to_p81: ['Dolby Vision profile 7 to 8.1 (lossy)', 'The base picture is unchanged, bit for bit; the full enhancement layer and its picture data are dropped.'],
  remux_to_mkv: ['Another file type (remux to MKV)', 'Every stream is copied unchanged, bit for bit, into a Matroska (.mkv) file; only the file type changes, and the original stays beside it.'],
  add_eac3_track: ['A compatible audio track (E-AC-3)', 'Every original stream is copied unchanged, bit for bit; one E-AC-3 track made from the original audio track is added and set as the default, and the original track stays.'],
  srt_sidecar: ['SRT subtitles beside the film (lossy)', 'An SRT file made from the styled (ASS/SSA) subtitle track is written beside the film; the text and timing of every line stay, the styling (positions, fonts, colours, karaoke) is lost, and the film itself is not touched.'],
};
// Why one fix is off although fixes are on (worker.remedies_off), by remedy and code.
const REMOFF = {
  hdr10plus_to_hdr10: {switched_off: 'switched off by PLAYDOCARR_HDR10PLUS_FIX=off', tools_missing: 'hdr10plus_tool is missing'},
  remux_to_mkv: {switched_off: 'switched off by PLAYDOCARR_REMUX_FIX=off'},
  add_eac3_track: {switched_off: 'switched off by PLAYDOCARR_AUDIO_FIX=off', tools_missing: 'the ffmpeg in use has no eac3 encoder'},
  srt_sidecar: {switched_off: 'off by default (it loses the styling); PLAYDOCARR_SRT_FIX=on turns it on'},
};
const remOffWords = o => (REMOFF[o.remedy] || {})[o.code] || o.code;
const remediesOffLine = list => (list || []).map(o => `<div class="mut small">${esc((FIXNAME[o.remedy] || [o.remedy])[0])} fix is off: ${esc(remOffWords(o))}. <a href="#/help?a=h-fixes">How to turn it on →</a></div>`).join('');
const remedyOff = (wk, r) => ((wk || {}).remedies_off || []).some(o => o.remedy === r);
// The kind of fix a finding's action runs (its recipe, which is also the remedy's name), where the
// two names differ: a container finding's remux_container action runs the remux_to_mkv recipe, an
// audio_codec finding's add_compatible_audio_track action the add_eac3_track one, a subtitle_burn_in
// finding's make_srt_sidecar action the srt_sidecar one.
const ACTKIND = {remux_container: 'remux_to_mkv', add_compatible_audio_track: 'add_eac3_track', make_srt_sidecar: 'srt_sidecar'};
const fixKindOf = f => ACTKIND[f.action] || f.action;
// An HDR10+ file the HDR10+ to HDR10 fix can help, by its finding's action.
const hdr10PlusFinding = x => x.findings.some(f => f.action === 'hdr10plus_to_hdr10');
// A file whose only stop is its file type, which the remux to MKV can help (the server decides it).
const remuxFinding = x => x.findings.some(f => f.action === 'remux_container' && f.remedy === 'lossless');
// A file whose only stop is its DTS or TrueHD sound, which an added audio track can help (the server
// decides it: the switch, the library's approval, the file).
const audioFinding = x => x.findings.some(f => f.action === 'add_compatible_audio_track' && f.remedy === 'additive');
// A file whose subtitles shown by default this device shows only by converting the video, which an SRT
// file beside the film can help (the server decides it: the switch, the file).
const subtitleFinding = x => x.findings.some(f => f.action === 'make_srt_sidecar' && f.remedy === 'lossy_needs_approval');
// The one subtitle track a file's finding, or an analysis, is about ('' = the one the file's own flags choose):
// an analysis of another track says nothing about this one, as the server rules.
const trackKey = t => t ? [t.index, t.language || '', t.title || ''].join('/') : '';
const aboutTrack = (x, a) => trackKey((x.findings.find(f => f.action === 'make_srt_sidecar') || {}).subtitle_track) === trackKey(a.subtitle_track);
// A plan item that waits for a person's yes on its file: a lossy one. One that adds an audio track loses
// nothing and needs none: its library's approval covers it.
const needsYes = i => i.action_class === 'lossy';
// What a file analysis found, by the loss class the server stores.
const LOSS = {
  lossless: ['ok', 'Can be fixed without loss'],
  lossy: ['warn', 'Extra Dolby Vision picture data; a playable copy would lose some (needs your approval)'],
  needs_analysis: ['unk', 'Could not tell'],
};
const WAIT = {playback: 'someone is watching', media_server_unreachable: 'the media server does not answer, so it counts as busy', quiet_period: 'playback just ended, waiting for a quiet minute', other_work: 'a fix is using the disk'};
const FIXWAIT = Object.assign({}, WAIT, {outside_window: 'outside your fix hours, or inside a break (Settings → Schedule & storage)', no_consent: 'the one-time lossless consent is not given (Settings → Schedule & storage)',
  nightly_limit: "tonight's limit is reached", canary: 'the first copy of the batch waits for your check', when_now: 'a plan asks to run now, outside your fix hours; you decide', decision: 'files of the plan wait for your decision', library_not_approved: 'their library is not approved for added audio tracks (Settings → Libraries); they run once you approve it',other_work: 'another film is being read', settings_invalid: 'the work settings cannot be read', store_error: 'a finished fix could not be saved yet; the database is retried',
  test: 'films wait for the test of their kind on the device', no_space: 'there is not enough free space for the next film; it starts when there is room', purge_reading: 'the service is reading a file whole on this library, before a cleanup or a replace; the fix starts when it ends', start_recovery: 'the queue could not start because of a database error; it is retried, and no fix runs until it works', journal_replay: 'changes an earlier run left unfinished are being finished first',
  server_version_untested: 'the media server runs a version this release was not tested with, so no fix starts (Settings → Connections)'});
// Why a worker is off, by code. The server's own text names container settings;
// those belong in Help, not here.
const AOFF = {disabled: 'it is turned off in the container settings', tools_missing: 'ffmpeg or dovi_tool is missing', no_library_roots: 'no library folders are set', scratch_unusable: 'the folder for temporary files cannot be used'};
const FOFF = Object.assign({}, AOFF, {tools_missing: 'ffmpeg, dovi_tool, mkvmerge or mkvpropedit is missing', library_read_only: 'the library folders are mounted read-only', not_configured: 'this server runs without fixes'});
const offWords = (list, map) => (list || []).map(o => typeof o === 'string' ? o : o.code).map(c => map[c] || 'not set up (' + c + ')').join('; ');
const offLine = (what, list, map, anchor) => `<span class="mut">${what} is off: ${esc(offWords(list, map) || 'not set up')}.</span> <a href="#/help?a=${anchor}">How to turn it on →</a>`;
// The media server's own codes, in plain words.
const SERVER_WORDS = {
  VideoRangeTypeNotSupported: 'HDR type not supported', AudioCodecNotSupported: 'audio format not supported',
  ContainerNotSupported: 'file type not supported', SubtitleCodecNotSupported: 'subtitle format not supported',
  VideoCodecNotSupported: 'video format not supported', AudioChannelsNotSupported: 'too many audio channels',
  VideoBitDepthNotSupported: 'colour depth not supported', VideoProfileNotSupported: 'video profile not supported',
  VideoLevelNotSupported: 'video level not supported', ContainerBitrateExceedsLimit: 'bitrate above the limit',
  VideoBitrateNotSupported: 'video bitrate above the limit', VideoResolutionNotSupported: 'resolution not supported',
  Transcode: 'transcoded', DirectPlay: 'played directly', DirectStream: 'repackaged (direct stream)',
};
const camelWords = c => c.replace(/([a-z])([A-Z])/g, '$1 $2').toLowerCase();
const plain = s => String(s ?? '').replace(/\b(Transcode|DirectPlay|DirectStream|[A-Z][a-z]+(?:[A-Z][a-z0-9]*)*(?:NotSupported|ExceedsLimit))\b/g, c => SERVER_WORDS[c] || camelWords(c));

// ---- State shared by the screens -------------------------------------------------
const S = {health: null, profiles: [], offered: null, settings: null, report: null, analyses: null, fixes: null, players: null, work: null, me: {name: '', role: ''},
  devices: [], devicesKept: false};
// The device is held by the server (GET /devices): the current one is the
// default device. With no device, the profile of a player confirmed as yours,
// else the first profile, and reports are made by profile as before.
const device = () => S.devices.find(d => d.is_default) || null;
const confirmedProfile = () => ((S.players || []).find(p => p.state === 'mine' && p.profile_id) || {}).profile_id || '';
// The profiles to choose from: those the server offers for the connected kind
// of media server (GET /profiles: offered), plus keep — a profile already
// chosen stays visible after the server kind changed.
const offeredProfiles = keep => S.profiles.filter(p => !S.offered || S.offered.includes(p.id) || (keep && p.id === keep));
const firstProfile = () => offeredProfiles()[0] || S.profiles[0];
// The preselected profile of a new device: the wanted one while the connected server's catalogue offers it,
// otherwise the first offered (a device bound under another kind of server keeps its own, but a new one never
// starts from it).
const newProfile = want => (want && (!S.offered || S.offered.includes(want))) ? want : ((firstProfile() || {}).id || '');
const profileId = () => { const d = device(); return d ? d.profile_id : (confirmedProfile() || (firstProfile() || {}).id || ''); };
const profile = () => S.profiles.find(p => p.id === profileId()) || (device() ? null : firstProfile());
const deviceChosen = () => !!(device() || confirmedProfile());
// Device writes are the owner's; a read or agent caller sees them read-only.
const canEditDevices = () => S.me.role === 'owner' && S.devicesKept;
// A connected media server that cannot tell HDR10+ from HDR10 (Emby: settings.media_server.capabilities
// reports_hdr10plus false) hides every file that fails only because of HDR10+. Home, the report and
// Devices say so once each; nothing else changes.
const hdr10PlusBlind = () => { const ms = (S.settings || {}).media_server || {}; return ms.source !== 'none' && !!ms.capabilities && ms.capabilities.reports_hdr10plus === false; };
// The saved key reads the library but the server refuses it what is playing (a Plex server's own token:
// settings.media_server.sessions_refused). The media server card and Devices say what to do instead.
const sessionsRefusedWords = () => { const ms = (S.settings || {}).media_server || {}; return ms.source !== 'none' && ms.sessions_refused ? ms.sessions_refused_help || 'This key cannot see what is playing.' : ''; };
const sessionsRefusedNote = id => { const w = sessionsRefusedWords(); return w ? `<div class="warn small" id="${id}">${esc(w)}</div>` : ''; };
// A Radarr or Sonarr the report could not read: said once, the report was made without it.
const connNotes = rep => (rep.connection_notes || []).map(n => `<div class="card small mut conn-note">${esc(n.message)}</div>`).join('');
const hdr10PlusNote = () =>hdr10PlusBlind() ? `<div class="card small mut" id="hdr10p-blind">${esc(cap1(kindName(S.settings.media_server.kind)))} does not tell HDR10+ from HDR10, so files that only fail because of HDR10+ are not found.</div>` : '';
// The current device in words: its name, then the profile it plays as.
const deviceWords = () => {
  const d = device(), p = profile();
  return d ? `${esc(d.name)} <span class="mut">(${esc(d.profile_name || 'a profile no longer installed')})</span>` : esc(p ? p.name : 'no device');
};
async function loadDevices() {
  try { const r = await api('/devices'); S.devices = r.devices || []; S.devicesKept = !!r.recording; }
  catch (e) { S.devices = []; S.devicesKept = false; }
  drawDeviceSwitch(); // another browser, the CLI or an agent may have switched it
}
// One time only: a browser that kept its device itself (before devices were
// held by the server) hands it over as "My device", then forgets it. This is
// the only place that reads the old key.
async function migrateLocalDevice() {
  const old = store.get('dpd_profile');
  if (!old) return;
  if (S.devices.length) { store.del('dpd_profile'); return; }
  if (!canEditDevices()) return; // an owner's page moves it
  try {
    const d = await api('/devices', {method: 'POST', json: {name: 'My device', profile_id: old}});
    S.devices = [d]; store.del('dpd_profile');
  } catch (e) { if (e.status >= 400 && e.status < 500) store.del('dpd_profile'); } // a refusal does not get better
}

async function loadBase() {
  const [h, p, s, pl, me] = await Promise.allSettled([api('/health'), api('/profiles'), api('/settings'), api('/players'), api('/whoami'), loadDevices()]);
  // Who this page acts as. The server enforces the role; the page only hides
  // what a read token would be refused (app.css: body[data-role=read]).
  S.me = me.status === 'fulfilled' ? me.value : {name: '', role: ''};
  document.body.dataset.role = S.me.role || '';
  if (h.status === 'fulfilled') S.health = h.value;
  if (p.status === 'fulfilled') { S.profiles = p.value.profiles || []; S.offered = p.value.offered || null; S.setups = p.value.setups || []; }
  if (s.status === 'fulfilled') S.settings = s.value;
  if (pl.status === 'fulfilled') S.players = pl.value.players || [];
  await migrateLocalDevice();
  S.work = null;
  if (S.health && S.health.fixes && S.health.fixes.on) { try { S.work = await api('/settings/work'); } catch (e) {} }
}
// What this version may do to an original (GET /health): the words about originals follow these two.
const replaceOn = () => !!(((S.health || {}).fixes || {}).replace_enabled);
// What happens to originals, wherever a fix is offered.
const origNever = () => replaceOn() ? 'An original is replaced only in a library where you chose that, and is then kept aside for undo.' : 'Originals are never touched.';
const heldPurgeOn = () => !!(((S.health || {}).fixes || {}).held_purge_enabled);
// The device switcher in the header: the server-held current device, which
// every screen reports for. Switching is the owner's (PUT /devices/{id});
// anyone else sees it disabled with the reason. No device yet: a link to pick one.
function drawDeviceSwitch() {
  const sel = $('#devsel'), pick = $('#devpick'), why = $('#devwhy'), d = device();
  const has = S.devices.length > 0;
  sel.classList.toggle('hide', S.devices.length < 2 && !!d); pick.classList.add('hide');
  if (!has) { sel.classList.add('hide'); return; }
  sel.replaceChildren();
  if (!d) sel.append(new Option('Choose a device', '', true, true));
  for (const x of S.devices) sel.append(new Option(x.name, x.id, false, !!d && x.id === d.id)); // names are untrusted: Option sets text, not HTML
  const off = !canEditDevices() ? 'Only the owner changes the current device.' : '';
  sel.disabled = !!off; sel.title = off || 'The device every screen reports for'; why.textContent = off;
}
$('#devsel').onchange = async ev => {
  const sel = ev.target, id = sel.value, d = device();
  if (!id || (d && d.id === id) || !canEditDevices()) { drawDeviceSwitch(); return; }
  sel.disabled = true;
  try {
    await api('/devices/' + encodeURIComponent(id), {method: 'PUT', json: {default: true}});
    S.report = null; await loadDevices(); route();
  } catch (e) { drawDeviceSwitch(); alertCard(e); }
};
// Phones: Help and Log out sit behind "⋯" (the bottom bar keeps the five tabs).
function closeMore() { $('#aux').classList.remove('open'); $('#more').setAttribute('aria-expanded', 'false'); }
$('#more').onclick = () => {
  const open = !$('#aux').classList.contains('open');
  $('#aux').classList.toggle('open', open); $('#more').setAttribute('aria-expanded', String(open));
};
document.addEventListener('keydown', e => { if (e.key === 'Escape' && $('#aux').classList.contains('open')) { closeMore(); $('#more').focus(); } });
document.addEventListener('click', e => { if (!e.target.closest('#more, #aux')) closeMore(); });
// A report belongs to the current device when it was made for it with its
// present profile, or (made before devices) for that profile alone.
const reportFor = (profileID, deviceID) => {
  const d = device();
  return d ? profileID === d.profile_id && (deviceID === d.id || !deviceID) : profileID === profileId();
};
// The newest stored report for the current device, or null.
async function latestReport() {
  await loadDevices(); // another browser, the CLI or an agent may have changed the current device
  if (S.report && reportFor(S.report.profile.id, S.report.device_id)) return S.report;
  const list = (await api('/reports')).reports || [];
  const row = list.find(r => reportFor(r.profile_id, r.device_id));
  S.report = row ? await api('/reports/' + encodeURIComponent(row.id)) : null;
  return S.report;
}
// Reads the open report again by its id. The server settles every report as it reads it (a remux
// an analysis refused since is report only), so a redraw after the analysis ran never reuses the
// copy loaded before it.
async function reloadReport(id) {
  S.report = await api('/reports/' + encodeURIComponent(id));
  return S.report;
}
async function newReport() {
  await loadDevices();
  const d = device();
  S.report = await api('/reports', {method: 'POST', json: d ? {device_id: d.id} : {profile_id: profileId()}});
  return S.report;
}
// The analysis and fix queues, fetched together.
async function loadJobs() {
  const [a, f] = await Promise.allSettled([api('/analyses'), api('/fixes'), loadOriginals()]);
  S.analyses = a.status === 'fulfilled' ? a.value : null;
  S.fixes = f.status === 'fulfilled' ? f.value : null;
}
// "Delete original" for films kept as both (GET /originals, the owner's): ORIGS is the last
// answer — {closed, message} while the replace gate is shut ("not offered in this version"),
// {items, waiting, frees_bytes, list_token} otherwise, null when it could not be read or the
// caller is not the owner.
let ORIGS = null;
async function loadOriginals() {
  if (!S.me || S.me.role !== 'owner') { ORIGS = null; return ORIGS; }
  try { ORIGS = await api('/originals'); }
  catch (e) { ORIGS = e.code === 'replace_gate_closed' ? {closed: true, message: e.message} : null; }
  return ORIGS;
}
const origOf = id => ORIGS && !ORIGS.closed ? (ORIGS.items || []).find(k => k.fix_id === id) || null : null;
const bySource = list => { const m = {}; for (const x of list || []) if (!m[x.source_id]) m[x.source_id] = x; return m; };
// Newest fix record per file (the list is not ordered by the server).
function newestFix() {
  const m = {};
  for (const x of (S.fixes || {}).fixes || []) {
    const t = Date.parse(x.finished_at || x.queued_at || 0), o = m[x.source_id];
    if (!o || t > Date.parse(o.finished_at || o.queued_at || 0)) m[x.source_id] = x;
  }
  return m;
}

// ---- Router -----------------------------------------------------------------------
const screens = {};
let timer = null;
// Every route() is one opening of a screen. An answer that arrives after the next opening belongs to a
// screen no longer shown: it must not draw or arm a timer (screens read routeGen when they start).
let routeGen = 0;
// The screen's poll, armed only while the opening that asked for it is still the current one.
function pollEvery(gen, fn, ms) { if (gen === routeGen) timer = setInterval(() => { if (gen === routeGen) fn(); }, ms); }
// Screens renamed in v1. Links already sent (notifications, bookmarks) name the
// old ones; they open the new screen with the same query, and the address is
// rewritten in place so Back does not bounce through the old name.
const MOVED = {overview: 'home', files: 'library', work: 'activity'};
// The nav tab a screen without its own tab belongs to.
const TAB_OF = {plans: 'activity', decisions: 'home', report: 'home', setup: 'home'};
// "#/files?v=x" -> "#/library?v=x"; null when the hash names no moved screen.
function movedHash(hash) {
  const m = /^#\/?([^/?]*)(.*)$/.exec(hash || '');
  return m && MOVED[m[1]] ? '#/' + MOVED[m[1]] + m[2] : null;
}
async function route() {
  clearInterval(timer); timer = null; routeGen++;
  const moved = movedHash(location.hash);
  if (moved) history.replaceState(history.state, '', moved);
  const [name0, qs] = location.hash.replace(/^#\/?/, '').split('?');
  // A screen may take one path argument: #/decisions/<id>.
  const [name1, ...rest] = (name0 || 'home').split('/');
  const name = screens[name1] ? name1 : 'home';
  let arg = rest.join('/'); try { arg = decodeURIComponent(arg); } catch (e) {}
  const fn = screens[name];
  const tab = '#/' + (TAB_OF[name] || name);
  document.querySelectorAll('#nav a, #aux a').forEach(a => {
    const on = a.getAttribute('href') === tab;
    a.classList.toggle('on', on);
    if (on) a.setAttribute('aria-current', 'page'); else a.removeAttribute('aria-current');
  });
  closeMore();
  // Set-up is a focused flow: one small card per step, no navigation around it.
  document.body.classList.toggle('onb', name === 'setup');
  drawDeviceSwitch();
  const v = $('#view');
  try { await fn(v, arg); } catch (e) { v.innerHTML = `<div class="card banner bad">${esc(e.message)}</div>`; }
  const anchor = new URLSearchParams(qs || '').get('a');
  // The linked part may sit inside a folded one: open what holds it.
  if (anchor) { const el = document.getElementById(anchor); for (let d = el && el.closest('details'); d; d = d.parentElement.closest('details')) d.open = true; if (el) el.scrollIntoView(); }
}
window.addEventListener('hashchange', route);
// In-page section links that do not re-render the screen.
document.addEventListener('click', e => {
  const a = e.target.closest('a[data-jump]'); if (!a) return;
  const el = document.getElementById(a.dataset.jump); if (!el) return;
  e.preventDefault();
  el.scrollIntoView({behavior: matchMedia('(prefers-reduced-motion: reduce)').matches ? 'auto' : 'smooth'});
});

// ---- Home -------------------------------------------------------------------------
// Home (decision 2026-12-23-one-question-interface): one status line and at most three cards: the one
// thing that matters now (homeState), the library in one line, the fixed films with their undo.
let CHECKING = false; // a check started on this page still runs
let CHECKFAIL = '';
screens.home = async v => {
  const ms = S.settings ? S.settings.media_server : {source: 'none'}, gen = routeGen;
  if (firstRunDue(ms)) { history.replaceState(history.state, '', '#/setup'); return route(); }
  let rep = null, bad = ''; if (ms.source !== 'none') { try { rep = await latestReport() } catch (e) { bad = e.message; } }
  const quiet = p => api(p).catch(() => null), offer = S.me.role === 'owner' && !store.get(APPSLATER);
  const [c, rv, run, purge, cv, ns] = await Promise.all([homeContext(), loadAnswer(), quiet('/settings/replace/run'), quiet('/purge'), offer ? quiet('/settings/connections') : null, offer ? quiet('/settings/notifications') : null]);
  // Every open decision is counted; the last answer's result does not outlive a visit.
  INMSG = null; INBOX = await inboxData();
  if (gen !== routeGen) return;
  const f = homeFacts(ms, rep, c, rv, run, INBOX, bad), state = homeState(f);
  v.innerHTML = `<h1 class="sr">Home</h1><div class="col">${homeStatus(f, c, purge)}<section class="card main" id="maincard" data-state="${state}">${mainCard(state, f)}</section>${rep ? libraryCard(rep) : ''}<div id="films"></div><div id="apps"></div></div>`;
  drawInbox();
  const films = () => { const el = $('#films'); if (!el) return; el.innerHTML = filmsCard((S.fixes || {}).fixes || [], purge, f); wireUndo((S.fixes || {}).fixes || [], async () => { films(); }); };
  films();
  $('#apps').innerHTML = f.answer && state !== 'error' && state !== 'answer' ? appsCard(cv, ns, !!$('#films section')) : '';
  const later = $('#appslater'); if (later) later.onclick = () => { store.set(APPSLATER, '1'); $('#apps').innerHTML = ''; };
  wireCheck();
  const ag = $('#hagain'); if (ag) ag.onclick = () => { CHECKFAIL = ''; route(); };
  if (state === 'question') askQuestion($('#maincard'), rv, {save: 'Save'}, () => route());
  const cont = $('#hgo'); if (cont) cont.onclick = async () => {
    cont.disabled = true;
    try { await api('/settings/replace/run', {method: 'POST'}); route(); }
    catch (e) { cont.disabled = false; $('#hgomsg').textContent = e.message; }
  };
  // Nobody has to ask for the first check: it only reads.
  if (state === 'checking' && !f.report && f.owner && !CHECKING && f.run.stage === 'off') {
    CHECKING = true;
    newReport().then(() => { CHECKFAIL = ''; }, e => { CHECKFAIL = e.message; }).finally(() => { CHECKING = false; if (gen === routeGen) route(); });
  }
  if ((['checking', 'reading', 'working', 'waiting', 'paused'].includes(state) || (state === 'blocked' && ['library_unread', 'files_not_found'].includes(f.run.code))) && !CHECKING) pollEvery(gen, () => { if (!homeBusy()) { S.report = null; route(); } }, 15000);
};
// A redraw must not take away what a person is in the middle of.
const homeBusy = () => { const a = document.activeElement; return Object.values(UNDO).some(u => u.step === 'ask' || u.step === 'busy') || (a && ['SELECT', 'INPUT', 'TEXTAREA'].includes(a.tagName)); };
// The facts the main card is chosen by, each read from the server.
function homeFacts(ms, rep, c, rv, run, ib, bad) {
  const recs = (S.fixes || {}).fixes || [], at = x => Date.parse(x.finished_at || x.queued_at || 0) || 0;
  const last = recs.filter(x => x.state === 'done' || x.state === 'failed' && x.error !== 'stopped by a person') // a person's Stop is no failure
   .sort((a, b) => at(b) - at(a))[0];
  return {
    untested: !!ms.version_known && !ms.version_tested && !ms.untested_allowed ? ms.version || 'unknown' : '',
    libs: c.libraries, apart: (rv || {}).answer === 'yes' ? pathsApart(rep, ((rv || {}).libraries || []).map(l => l.root)) : '',
    error: bad || CHECKFAIL || (S.fixes ? rv ? '' : 'Your answer could not be read.' : 'The fixes could not be read.'), server: ms.source !== 'none', device: deviceStepDone(), report: !!rep,
    owner: S.me.role === 'owner', fxOn: c.fxOn, answer: (rv || {}).answer || '', yes: (rv || {}).answer === 'yes', days: (rv || {}).undo_days, run: run || {stage: 'off'},
    asks: ((ib || {}).ds || []).length, waits: recs.filter(x => x.state === 'done' && x.canary_state === 'waiting'),
    jobs: recs.filter(x => x.state === 'queued' || x.state === 'running'), failed: last && last.state === 'failed' ? last : null,
    left: rep ? reportGroups(rep).groups.filter(g => g.sec === 'copy').reduce((t, g) => t + g.films.length, 0) : 0, work: c.work,
  };
}
// Which one card Home shows. The order is the point: what cannot be trusted, then what is missing, then what
// asks a person, then what runs by itself.
function homeState(f) {
  if (f.error) return 'error';
  if (!f.server || !f.device) return 'setup';
  if (f.owner && !f.answer) return 'question';
  if (f.asks) return 'answer';
  if (f.run.stage === 'paused' && !f.jobs.length) return 'paused';
  if (!f.report && f.run.stage === 'blocked') return 'blocked';
  if (!f.report || f.run.stage === 'checking') return 'checking';
  if (f.answer && f.answer !== 'no' && !f.fxOn) return 'off';
  if (f.yes && f.untested) return 'untested';
  if (f.apart) return 'paths';
  if (f.jobs.length) return 'working';
  if (f.waits.length) return 'waiting';
  if (f.run.stage === 'blocked') return 'blocked';
  if (f.failed) return 'failed';
  return f.run.stage === 'reading' ? 'reading' : 'steady';
}
// A time within a day as its hour, a later one with its date.
const clock = t => { const d = new Date(t); return d - Date.now() < 864e5 ? d.toLocaleTimeString([], {hour: '2-digit', minute: '2-digit'}) : when(t); };
// The line on top: what this server does with files, and when it works next.
function homeStatus(f, c, purge) {
  const st = (c.work || {}).status || {}, held = ((purge || {}).items || []).some(x => x.kind === 'held_original' && x.state !== 'gone');
  const next = st.open ? 'working hours now' : st.next_open ? `next run ${esc(clock(st.next_open))}` : '';
  const words = !f.answer || f.answer === 'no' ? ['Report only', held ? 'deletion paused' : 'nothing changed']
    : f.answer === 'custom' ? ['Custom', 'per library'] : !f.fxOn ? ['Report only', 'fixing is off'] : f.untested ? ['Report only', 'server version untested'] : (f.run || {}).stage === 'paused' ? ['Paused', f.days ? `${f.days}-day undo` : 'no undo'] : ['Replacing', f.days ? `${f.days}-day undo` : 'no undo', next];
  return `<p class="status"><i class="${f.yes && f.fxOn && !f.untested && (f.run || {}).stage !== 'paused' ? 'on' : ''}"></i>${words.filter(Boolean).join(' · ')}</p>`;
}
// The main card: a heading, one sentence, one action. Titles and messages are data: escaped.
function mainCard(state, f) {
  const card = (title, text, act = '') => `<h2>${title}</h2>${text ? `<p class="mut">${text}</p>` : ''}${act ? `<div class="acts">${act}</div>` : ''}`;
  const go = (href, text) => `<a class="btn" href="${href}">${text}</a>`, run = f.jobs.find(x => x.state === 'running'), film = x => esc(x.title || x.source_id);
  switch (state) {
    case 'error': return card('Something could not be read', esc(f.error), '<button id="hagain">Try again</button>');
    case 'setup': return card(f.server ? 'Choose your device' : 'Connect your media server', f.owner ? '' : settingsOff(), f.owner ? go('#/setup', 'Continue') : '');
    case 'question': return '';
    case 'answer': return '<div id="inbox"></div>';
    case 'checking': return card('Checking your library…', 'This only reads. A large library takes a moment.');
    case 'off': return card('Fixing is off', offWords(((S.health || {}).fixes || {}).off, FOFF) || 'It is not set up.', go('#/help?a=h-fixes', 'Turn it on'));
    case 'untested': return card('This server version is untested', `Version ${esc(f.untested)}: only listing until a release supports it.`, go('#/settings', 'Open Settings'));
    case 'paths': return card('Your files were not found', `Your media server names <code>${esc(f.apart)}</code>, outside your library folders.`, go('#/help?a=h-analysis', 'How to fix'));
    case 'working': return run ? card('Fixing now', film(run) + (f.jobs.length > 1 ? ` · ${f.jobs.length - 1} more after it` : '')) : card(`${plural(f.jobs.length, 'film')} in line`, waitWords(f));
    case 'waiting': return card('A test film is almost ready', esc(listWaitWords(isSrt(f.waits[0]))));
    case 'paused': return card('Fixing is paused', 'You pressed Stop. Nothing new starts by itself.', `<button id="hgo" ${f.owner ? '' : 'disabled'}>Continue</button>`) + '<p id="hgomsg" class="bad" role="alert"></p>';
    case 'blocked': if (f.run.code === 'library_unread') return card('Your library could not be read', esc(cap1(f.run.message)), go('#/settings', 'Open Settings'));
      if (f.run.code === 'files_not_found') return card("Your files can't be reached", `Your media server names <code>${esc(f.run.message)}</code>. This service can't read it there.`, go('#/help?a=h-analysis', 'How to fix'));
      if (f.run.code === 'over_limit') return card('A film is too large', esc(cap1(f.run.message)), go('#/settings?a=s-fixing', 'Open Settings'));
      return card('A test film cannot start', esc(cap1(f.run.message)), go(f.run.code === 'fix_failed' ? '#/activity?t=history' : '#/help?a=h-fixes', f.run.code === 'fix_failed' ? 'See why' : 'What helps'));
    case 'failed': return card('A film could not be fixed', film(f.failed), go(`#/activity?t=history&a=fx-${esc(encodeURIComponent(f.failed.id))}`, 'See why'));
    case 'reading': return card(`Reading ${plural(f.run.unread, 'film')} to fix…`, "Only films that can't play directly are read. Nothing is changed.");
  }
  if (!f.left) return card('Nothing left to fix', f.yes ? 'New films are checked every day.' : '');
  return card(`${plural(f.left, 'film')} can be fixed`, f.yes ? 'They wait for their turn.' : f.answer === 'no' ? 'You chose to list only.' : '', go('#/report', 'See them'));
}
// The other apps this service can work with, offered on Home until each is connected or a person says not
// now (this browser remembers). Beside the fixed films it is one line: Home stays at three cards.
const APPSLATER = 'dpd_apps_later';
function appsCard(cv, ns, brief) {
  const rows = [];
  if (cv && !(cv.arr || []).length) rows.push(['Radarr, Sonarr', 'They keep track of every replaced file.', 's-arr']);
  if (cv && !cv.qbittorrent) rows.push(['qBittorrent', 'Films that still seed keep their original.', 's-qbit']);
  if (ns && !(ns.telegram || {}).enabled && !(ns.webhook || {}).enabled) rows.push(['Telegram', 'Asks you when a test film is ready.', 's-telegram']);
  if (!rows.length) return '';
  if (brief) return `<p class="mut"><a href="#/settings?a=s-connections">Connect ${rows.map(r => r[0]).join(', ')}</a> · <button id="appslater" class="link">Not now</button></p>`;
  return `<section class="card"><h2>Connect your other apps</h2><p class="mut">Optional. Fixing works without them.</p>
    <ul class="films">${rows.map(([name, why, at]) => `<li><span><b>${name}</b><small>${why}</small></span><a href="#/settings?a=${at}" aria-label="Connect ${name}">Connect</a></li>`).join('')}</ul>
    <div class="acts"><button id="appslater" class="link">Not now</button></div></section>`;
}
// Why the queued films are not being fixed this moment.
function waitWords(f) {
  const wk = (S.fixes || {}).worker || {}, st = (f.work || {}).status || {}, wait = wk.waiting || {};
  if (wait.reason === 'playback') return 'Someone is watching. Fixing starts when they finish.';
  if (f.jobs.some(x => x.outside_window) || st.open) return wait.detail ? esc(cap1(wait.detail)) + '.' : 'Fixing starts when nobody is watching.';
  return st.next_open ? `Fixing starts ${esc(when(st.next_open))}.` : 'Your breaks cover every fix hour.';
}
// The library in one line, a bar and the way to its films.
function libraryCard(rep) {
  const by = rep.summary.by_verdict || {}, n = k => Math.max(0, Number(by[k]) || 0), bad = n('will_not_direct_play') + n('plays_with_reduced_quality');
  return `<section class="card"><h2>${bad ? `${bad} of ${plural(rep.summary.files || 0, 'file')} can't play directly` : 'Every file plays directly'}</h2>
    <p class="mut">${n('unknown') ? `${n('unknown')} not known · ` : ''}checked ${esc(when(rep.created_at).split(',')[0])}</p>
    <div class="vbar" aria-hidden="true">${CREDITS.filter(c => n(c[0]) > 0).map(([k, , pat]) => `<i class="${pat}" style="flex-grow:${n(k)}"></i>`).join('')}</div>
    <div class="acts"><a href="#/library">See files</a>${S.me.role === 'read' ? '' : '<button id="go" class="link">Check again</button>'}</div><p id="gomsg" class="bad" role="status"></p></section>`;
}
// The films fixed last, each with its undo and the day its original goes (GET /purge).
const FILMROWS = 6;
const filmWord = x => x.state === 'undone' ? 'Undone' : x.canary_state === 'waiting' ? 'Ready to test' : (x.result || {}).replaced ? 'Replaced' : isSrt(x) ? 'Subtitles added' : 'Copy added';
function originalWords(x, purge, f) {
  const p = ((purge || {}).items || []).find(i => i.fix_id === x.id && (x.state === 'undone' ? ['undone_copy', 'undone_copy_link_only'] : ['held_original']).includes(i.kind));
  if (!p) return x.state === 'undone' && (x.result || {}).replaced ? 'original is back' : ''; // a copy beside its original took nothing away
  const held = p.kind === 'held_original', what = held ? 'original' : 'copy';
  if (p.state === 'gone') return `${what} deleted`;
  // A date is a promise: only where the film's own library lets the service delete by itself.
  const l = (f.libs || []).find(l => l.root === p.root) || (f.libs || []).find(l => (p.pool_name || p.name || '').startsWith(l.root.replace(/\/+$/, '') + '/'));
  if (f.answer === 'no' || !l || !(held ? (l.settings || {}).auto_purge && !l.delete_waits : l.undone_copies_purge)) return held ? 'deletion paused' : 'copy kept';
  if (p.state === 'waiting' && p.eligible_at && Date.parse(p.eligible_at) > Date.now()) return `${what} deleted after ${esc(when(p.eligible_at).split(',')[0])}`;
  return p.state === 'eligible' ? `${what} can be deleted now` : `${what} kept`;
}
function filmsCard(recs, purge, f) {
  const at = x => Date.parse(x.undone_at || x.finished_at || 0) || 0, rows = recs.filter(x => x.state === 'done' || x.state === 'undone').sort((a, b) => at(b) - at(a));
  if (!rows.length) return '';
  return `<section class="card"><h2>Fixed films</h2><ul class="films">${rows.slice(0, FILMROWS).map(x => {
    const u = UNDO[x.id] || {}, o = originalWords(x, purge, f), id = esc(x.id), busy = u.step === 'busy';
    const act = u.step === 'ask' || busy ? `<span class="acts"><button data-undo-yes="${id}" ${busy ? 'disabled' : ''}>${busy ? 'Undoing…' : 'Undo'}</button><button class="ghost" data-undo-no="${id}" ${busy ? 'disabled' : ''}>Keep</button></span>`
      : undoable(x) && f.owner && u.step !== 'done' ? `<button class="link" data-undo="${id}" aria-label="Undo ${esc(x.title || x.source_id)}">Undo</button>` : '';
    return `<li><span><b>${esc(x.title || x.source_id)}</b><small>${u.step === 'ask' || busy ? `Undo this fix? ${esc(undoOrig(x))}` : u.step === 'bad' ? `<span class="bad">${esc(u.text)}</span>` : u.step === 'done' ? 'Undone' : filmWord(x) + (o ? ' · ' + o : '')}</small></span>${act}</li>`;
  }).join('')}</ul>${rows.length > FILMROWS ? '<div class="acts"><a href="#/activity?t=history">See all</a></div>' : ''}</section>`;
}
// What Home's side column and the report's choice read besides the report, fetched together: the
// library folders with their free space, the fix and analysis records, the fix hours, the libraries'
// presets, what the current device remembers about each kind of fix, and (the owner's to read) the
// tokens and notification channels, and the copies waiting for seeding to end. A part that cannot be
// read is null; its line then says less.
async function homeContext() {
  const fxOn = !!(S.health && S.health.fixes && S.health.fixes.on), d = device();
  const [pr, wk, pl, kd] = await Promise.allSettled([api('/filesystem-probes'), fxOn ? api('/settings/work') : null,
    api('/settings/placement'), fxOn && d ? api('/devices/' + encodeURIComponent(d.id) + '/fix-kinds') : null, loadJobs()]);
  const val = p => p.status === 'fulfilled' ? p.value : null;
  if (val(wk)) S.work = val(wk);
  return {fxOn, probes: (val(pr) || {}).probes || [], work: fxOn ? val(wk) || S.work : null, libraries: (val(pl) || {}).libraries || null, kinds: val(kd)};
}
// "Check my library" (POST /reports): a read of the media server; nothing is changed.
const checkCard = (ms, rep) => ms.source === 'none'
  ? `<div class="card"><a class="btn" href="#/settings?a=s-server">Connect your media server</a><div class="mut small">Its address and API key, in Settings.</div></div>`
  : `<div class="card"><button id="go" ${rep ? 'class="outline strong" ' : ''}style="width:100%">Check my library</button><div id="gomsg" class="mut small" role="status">${rep ? '' : 'One read of the media server; nothing is changed.'}</div></div>`;
function wireCheck() {
  const go = $('#go'); if (!go) return;
  go.onclick = async () => {
    go.disabled = true; go.textContent = 'Checking…';
    CHECKING = true;
    try { await newReport(); CHECKING = false; route(); } catch (e) { CHECKING = false; if (!$('#gomsg')) return; $('#gomsg').textContent = e.message; go.disabled = false; go.textContent = 'Check my library'; }
  };
}
// A fix whose copy sits beside its original: done, past the canary check (or no canary), no regression.
const isConfirmedCopy = fx => !!fx && fx.state === 'done' && (!fx.canary || fx.canary_state === 'passed') && !fx.regression;
// The verdicts of the proportional bar on Home, in its order (decoration only: the numbers carry the meaning).
const CREDITS = [['direct_play_expected', 'ok', 'cr-ok'], ['plays_with_reduced_quality', '', 'cr-low'],
  ['will_not_direct_play', 'acc', 'cr-no'], ['unknown', 'unk', 'cr-unk']];

// ---- The report → choice (design user-flow-v1, conditions 1–2) -----------------------------
// The report grouped by what the TV needs, advice only → fixes that make a copy → cannot be fixed
// yet. A kind of fix is one group: the same source problem and the same fix recipe (the finding's
// action), never split by resolution or bitrate. Format names stay under "details".
const COPYREM = {lossless: 1, needs_analysis: 1, lossy_needs_approval: 1, additive: 1};
const NEED = {container: 'The TV needs another file type', video_codec: 'The TV needs another video format',
  audio_codec: 'The TV needs another audio format', audio_default_track: 'The TV needs another audio track picked',
  hdr_range_type: 'The TV needs another kind of HDR', dv_fallback: 'Dolby Vision falls back to plain HDR on this TV',
  dv_profile_5: 'The TV cannot show this kind of Dolby Vision', dv_profile_7: 'The TV needs Dolby Vision profile 8.1',
  dv_range_type: 'The TV app does not play this variant of Dolby Vision',
  dv_profile_unlisted: 'Not known which kinds of Dolby Vision the TV shows', no_video_info: 'The media server says nothing about the picture',
  subtitle_burn_in: 'The TV shows these subtitles only by converting the video',
  not_known: 'Not known whether the TV plays the format',
  player_bitrate_cap: 'The bitrate is over a streaming limit — raise the app\'s maximum bitrate (or, away from home, the server\'s)'};
const RSECTIONS = [['advice', 'Advice only — no copy needed', 'A setting, another track or another app fixes these; nothing is converted.'],
  ['copy', 'Fixes that make a copy', () => `${replaceOn() ? 'A verified copy of each film is made' : 'A verified copy is added next to each original'} during your fix hours. ${origNever()} Copies can be undone.`],
  ['none', 'Cannot be fixed yet', 'This version has no safe fix for these; they are reported only.']];
const cap1 = s => { s = String(s || ''); return s.charAt(0).toUpperCase() + s.slice(1); };
// Fix records that already cover a file: it is not offered again.
const LIVEFIX = {queued: 1, running: 1, done: 1};
// Items an open plan still holds (waiting for approval, for its test, or approved): a new plan leaves
// their films out, as it does a film with a live fix (the server's in_another_plan).
const PLANHOLD = {pending: 1, approved: 1, held: 1};
const heldByPlans = ps => new Set((ps || []).flatMap(p => (p.items || []).filter(i => PLANHOLD[i.state]).map(i => i.source_id)));
// What a fix of a film adds, for the nights and space estimates: a copy the film's size, an SRT file
// beside it at most fix.SRTMaxBytes, as the worker counts it toward the nightly limit and free space.
const SRTMAX = 32 * 1024 * 1024;
const fixBytes = (size, kind) => kind === 'srt_sidecar' ? SRTMAX : size || 0;
// held: the source ids open plans hold (heldByPlans); they count with the films already fixed or queued.
function reportGroups(rep, held) {
  const fixes = newestFix(), by = {}, wk = (S.fixes || {}).worker;
  let fixed = 0, unknown = 0, planned = 0;
  for (const x of rep.results || []) {
    if (x.verdict === 'direct_play_expected') continue;
    const fx = fixes[x.file.source_id];
    if (fx && LIVEFIX[fx.state]) { fixed++; continue; }
    if (held && held.has(x.file.source_id)) { fixed++; planned++; continue; }
    const fs = x.findings || [], cf = fs.find(f => FIXKIND[fixKindOf(f)] && COPYREM[f.remedy]), af = fs.find(f => f.remedy === 'advice');
    let sec, key, label, off = false;
    if (cf) { key = fixKindOf(cf); off = remedyOff(wk, key); sec = off ? 'none' : 'copy'; label = FIXKIND[key]; }
    else if (x.verdict === 'unknown' && !af) { unknown++; continue; }
    else {
      const f0 = af || fs[0] || {code: 'other', reason: 'no reason given'};
      sec = af ? 'advice' : 'none'; key = f0.code.startsWith('not_known_') ? 'not_known' : f0.code;
      label = NEED[key] || cap1(plain(f0.reason));
    }
    const g = by[sec + '/' + key] = by[sec + '/' + key] || {sec, key, label, off, films: [], bytes: 0, max: 0, lossy: 0, adds: 0, analysis: 0, formats: []};
    const z = sec === 'copy' ? fixBytes(x.file.size, key) : x.file.size || 0; // no fix to run: the films' own size
    g.films.push(x); g.bytes += z; g.max = Math.max(g.max, z);
    for (const f of fs) { const w = plain(f.reason); if (w && !g.formats.includes(w)) g.formats.push(w); }
    if (sec === 'copy') { const r = remedyOf(x, cf) || []; if (cf.remedy === 'additive') g.adds++; else if (r[0] === 'warn') g.lossy++; if (r === REMEDY.needs_analysis) g.analysis++; }
  }
  const order = RSECTIONS.map(s => s[0]);
  const groups = Object.values(by).sort((a, b) => order.indexOf(a.sec) - order.indexOf(b.sec) || b.films.length - a.films.length);
  return {groups, fixed, unknown, planned};
}
// "N films already fixed or queued", naming open plans when they hold some of them.
const fixedWords = gs => `${plural(gs.fixed, 'film')} already fixed${gs.planned ? ', queued or in an open plan' : ' or queued'}`;
// Nights a number of bytes takes under the nightly limit; working space while one film converts.
const nightsOf = (bytes, c) => { const l = (((c.work || {}).settings) || {}).nightly_rewrite_limit_bytes || 0; return l ? Math.max(1, Math.ceil(bytes / l)) : 0; };
const workSpace = (max, c) => max * ((((c.work || {}).settings) || {}).scratch_reserve_factor || 1.75);
const nightsWord = n => n ? 'about ' + plural(n, 'night') : 'nights not known';
// Free space on the library folders, in words: one folder's, or each folder's.
function freeWords(c) {
  const ps = c.probes.filter(p => typeof p.free_bytes === 'number');
  if (!ps.length) return 'free space not known';
  return ps.length === 1 ? gb(ps[0].free_bytes) + ' free' : ps.map(p => `${gb(p.free_bytes)} free on <code>${esc(p.root)}</code>`).join(', ');
}
// The space copies need against what is free above the floor, per library disk (roots reporting the same
// free space share one), by the fix's own rule as the server states it on each library folder
// (GET /filesystem-probes): with scratch on the library's filesystem a film needs scratch reserve × its
// size there at its turn; with scratch elsewhere it needs copy_share × its size here and scratch_share ×
// its size on scratch. The floor is the larger of Fixing's and the library's, and each copy stays after.
// The queue starts a film only when it fits; the others wait for room.
// Smallest first, so "fit" is an estimate. null when no free space is known or no film lies under a folder.
function spaceFor(spots, c) {
  const w = ((c.work || {}).settings) || {}, reserve = w.scratch_reserve_factor || 1.75, map = pathMapOf(), pools = {};
  const floorOf = root => Math.max(w.library_free_floor_bytes || 0, (((c.libraries || []).find(l => l.root === root) || {}).settings || {}).floor_bytes || 0);
  for (const p of c.probes) {
    if (typeof p.free_bytes !== 'number') continue;
    const o = pools[p.free_bytes] = pools[p.free_bytes] || {free: p.free_bytes, floor: 0, roots: [], sizes: [], sep: null};
    o.roots.push(p.root); o.floor = Math.max(o.floor, floorOf(p.root));
    if (p.scratch_same_filesystem === false && typeof p.scratch_free_bytes === 'number') o.sep = {free: p.scratch_free_bytes, share: p.scratch_share, copy: p.copy_share};
  }
  for (const x of spots) {
    const lp = mapLocal(x.path || '', map), o = Object.values(pools).find(q => q.roots.some(r => underDir(lp, r)));
    if (o) o.sizes.push(x.size || 0);
  }
  const sp = {need: 0, free: 0, floor: 0, n: 0, fit: 0, short: false, libShort: false, scratchNeed: 0, scratchFree: 0, scratchShort: false};
  for (const o of Object.values(pools)) {
    if (!o.sizes.length) continue;
    o.sizes.sort((a, b) => a - b);
    const sep = o.sep, here = sep ? sep.copy : 1, big = o.sizes[o.sizes.length - 1];
    let kept = 0;
    for (const z of o.sizes) {
      const ok = sep ? kept + z * here + o.floor <= o.free && z * sep.share <= sep.free : kept + z * reserve + o.floor <= o.free;
      if (ok) { kept += z * here; sp.fit++; }
    }
    const need = o.sizes.reduce((t, z) => t + z * here, 0) + (sep ? 0 : big * (reserve - 1));
    const libShort = need + o.floor > o.free, scratchShort = !!sep && big * sep.share > sep.free;
    Object.assign(sp, {need: sp.need + need, free: sp.free + o.free, floor: sp.floor + o.floor, n: sp.n + o.sizes.length,
      libShort: sp.libShort || libShort, scratchShort: sp.scratchShort || scratchShort, short: sp.short || libShort || scratchShort});
    if (sep) { sp.scratchNeed = Math.max(sp.scratchNeed, big * sep.share); sp.scratchFree = sep.free; }
  }
  return sp.n ? sp : null;
}
// Where a fix writes and how much (fixBytes): the films of the report's groups, or a plan's items.
const filmSpots = groups => groups.flatMap(g => g.films.map(x => ({path: x.file.path, size: fixBytes(x.file.size, g.key)})));
const itemSpots = items => items.map(i => ({path: i.server_path, size: fixBytes(i.size, i.recipe)}));
// The first line when the copies do not fit: what they need, what is free, and what happens then.
const shortHTML = (sp, these = 'these copies') => sp && sp.short
  ? `<div class="small bad">${sp.libShort ? `<b>Not enough space: ${these} need about ${gb(sp.need)}, ${gb(sp.free)} is free</b>${sp.floor ? ` and ${gb(sp.floor)} must stay free` : ''}. ` : ''}` +
    `${sp.scratchShort ? `<b>Not enough scratch space: the largest film needs about ${gb(sp.scratchNeed)} there while it converts, ${gb(sp.scratchFree)} is free.</b> ` : ''}` +
    `About ${sp.fit} of ${plural(sp.n, 'film')} fit; the rest wait for room.</div>` : '';
function groupHTML(g, c) {
  const n = g.films.length;
  const nums = g.sec === 'copy' ? `${plural(n, 'film')} · ${nightsWord(nightsOf(g.bytes, c))} · keeps <span class="num">${gb(g.bytes)}</span> more · <span class="num">${gb(workSpace(g.max, c))}</span> working space while converting`
    : `${plural(n, 'film')} · <span class="num">${gb(g.bytes)}</span>`;
  const notes = [g.lossy ? `<div class="small warn">${plural(g.lossy, 'film')} only with a lossy copy: each needs its own yes on the plan.</div>` : '',
    g.adds ? `<div class="mut small">${plural(g.adds, 'film')} with a newly encoded audio track added; the original track stays.</div>` : '',
    g.analysis ? `<div class="mut small">${plural(g.analysis, 'film')} ${g.analysis === 1 ? 'waits' : 'wait'} for file analysis to tell whether the fix is lossless.</div>` : '',
    g.off ? `<div class="mut small">This fix is off on this server. <a href="#/help?a=h-fixes">How to turn it on →</a></div>` : ''].join('');
  const shown = g.films.slice(0, 50).map(x => esc(x.file.title)).join(', ') + (n > 50 ? `, and ${n - 50} more` : '');
  return `<div class="st ${g.sec === 'copy' ? 'wait' : g.sec === 'advice' ? 'done' : 'skip'} wrow" data-group="${esc(g.sec + '/' + g.key)}"><div class="wh"><span class="sw">${esc(g.label)}</span></div>
    ${g.sec === 'copy' ? shortHTML(spaceFor(filmSpots([g]), c)) : ''}<div class="small">${nums}</div>${notes}<details class="more small"><summary>Details</summary><div class="mut">${g.formats.map(esc).join(' · ')}</div><div>${shown}</div></details></div>`;
}
// The whole report by section, with the copies' total against the free space.
function groupsHTML(gs, c) {
  let h = '';
  for (const [sec, title, say] of RSECTIONS) {
    const sub = typeof say === 'function' ? say() : say;
    const list = gs.groups.filter(g => g.sec === sec);
    if (!list.length) continue;
    h += `<h2>${title}</h2><div class="mut small">${sub}</div><div class="card wlist">${list.map(g => groupHTML(g, c)).join('')}</div>`;
  }
  const copy = gs.groups.filter(g => g.sec === 'copy');
  if (copy.length) {
    const t = copy.reduce((a, g) => ({films: a.films + g.films.length, bytes: a.bytes + g.bytes, max: Math.max(a.max, g.max)}), {films: 0, bytes: 0, max: 0});
    h += `<div class="card small">${copy.length > 1 ? shortHTML(spaceFor(filmSpots(copy), c), 'the copies') : ''}<b>In total:</b> ${plural(t.films, 'film')} to copy · ${nightsWord(nightsOf(t.bytes, c))} · the copies keep <span class="num">${gb(t.bytes)}</span> more on your library disk, against ${freeWords(c)} · up to <span class="num">${gb(workSpace(t.max, c))}</span> of working space while one film converts.</div>`;
  }
  if (gs.fixed) h += `<div class="mut small">${fixedWords(gs)} — see Activity.</div>`;
  if (gs.unknown) h += `<div class="mut small">${plural(gs.unknown, 'film')} not known yet — <a href="#/library?v=unknown">Library</a> says why.</div>`;
  return h;
}
// The choice after the report: the step it is on and the key that makes a double click one plan.
let CHOICE = {};
const RISKNOTE = x => `We work out what your TV plays from what your media server reports. That is sometimes wrong. If it is, the copies use about ${gb(x)} and still won't play directly. ${origNever()} Copies can be undone.`;
// Why the choice cannot be made here, or ''. A plan names a device and a report made for it.
function choiceBlocked(rep, c) {
  const d = device();
  if (!c.fxOn) return offLine('Fixes', ((S.health || {}).fixes || {}).off, FOFF, 'h-fixes') + ' <span class="mut">Until then the report is the result: nothing is converted.</span>';
  if (!d) return `Plans are made for a named device. <a href="#/devices">Name your device →</a>`;
  if (!rep.device_id) return `This check was made before devices were named. <button id="rgo" class="small">Check again for ${esc(d.name)}</button>`;
  if (rep.device_id !== d.id) return `This check was made before ${esc(d.name)} was the current device. <button id="rgo" class="small">Check again</button>`;
  if (S.me.role !== 'owner') return 'Choosing what to fix is the owner\'s. An agent proposes a plan with its own tools (playdocarr plan propose, or the propose_plan tool).';
  return '';
}
// What the device remembers per kind: recipe → confirmed | not_tested | does_not_work.
const kindStates = c => { const m = {}; for (const k of (c.kinds || {}).kinds || []) m[k.recipe] = k.state; return m; };
// The open plans of the current device, linked: the report does not offer the same choice again.
function openPlansHTML(ps) {
  const films = p => plural((p.items || []).length, 'film');
  if (ps.length === 1) return `<div class="small">A plan for this device is open — ${films(ps[0])}. <a href="${planHref(ps[0].id)}">Open it →</a></div>`;
  return `<div class="small">${ps.length} plans for this device are open:</div><ul class="plain small">${ps.map(p => `<li>${films(p)}, made ${esc(when(p.created_at))}. <a href="${planHref(p.id)}">Open it →</a></li>`).join('')}</ul>`;
}
// open: the device's open plans (openPlansFor), [] when none, null when they could not be read.
function choiceHTML(rep, c, gs, dry, open) {
  const copy = gs.groups.filter(g => g.sec === 'copy');
  // Only advice left: the open plan, if any, is still the way on.
  if (!copy.length) return open && open.length ? `<h2>What next</h2><div class="card" id="choice">${openPlansHTML(open)}</div>` : '';
  const why = choiceBlocked(rep, c);
  let h = `<h2>What next</h2><div class="card" id="choice">`;
  if (why) return h + `<div class="small">${why}</div></div>`;
  if (!dry || dry.error) return h + `<div class="small bad">What a plan would hold could not be read${dry && dry.error ? ': ' + esc(dry.error) : ''}.</div></div>`;
  // Every number below is the server's: the plans these two choices would make (POST /plans, dry_run).
  const tp = dry.test, its = tp.items || [], all = dry.untested.items || [], kinds = {};
  for (const it of its) {
    const k = kinds[it.recipe] = kinds[it.recipe] || {label: FIXKIND[it.recipe] || it.recipe, films: 0, test: false, conf: false};
    k.films++; if (it.test) k.test = true; if (it.no_canary) k.conf = true;
  }
  const ks = Object.values(kinds), test = ks.filter(k => k.test), conf = ks.filter(k => k.conf);
  const dnwN = (tp.refused || []).filter(r => r.code === 'kind_does_not_work').length, rem = kindStates(c);
  const dnw = copy.filter(g => rem[g.key] === 'does_not_work');
  const other = (tp.refused || []).filter(r => r.code !== 'kind_does_not_work');
  const taken = new Set([...its, ...(tp.refused || [])].map(x => x.source_id));
  const left = copy.reduce((t, g) => t + g.films.filter(x => !taken.has(x.file.source_id)).length, 0);
  const extra = all.reduce((t, i) => t + fixBytes(i.size, i.recipe), 0), an = (S.analyses || {}).worker || {};
  let after = '';
  if (left) after += `<div class="small" style="margin-top:6px">${plural(left, 'film')} ${left === 1 ? 'is' : 'are'} not in the plan yet: a plan takes a film once file analysis has read it and found a safe fix. Reading changes nothing.</div>` +
    (an.on ? `<div class="row" style="margin-top:6px"><button id="ranalyse" class="${its.length ? 'outline strong' : ''}">Analyse the films that need it</button><span id="ranmsg" class="mut small" role="status"></span></div>`
      : `<div class="small">${offLine('File analysis', an.off_reasons, AOFF, 'h-analysis')}</div>`);
  if (other.length) after += `<details class="small" style="margin-top:6px"><summary>${plural(other.length, 'film')} left out</summary><ul class="plain">${other.map(x => `<li>${esc(x.title || x.source_id)}: ${esc(x.reason)}</li>`).join('')}</ul></details>`;
  // An open plan for this device: the way on is that plan. Films no plan holds yet (analysed since,
  // say) may still be planned, by choice, with the same two buttons.
  if (open && open.length && !CHOICE.more && !CHOICE.step) {
    h += openPlansHTML(open);
    if (its.length) h += `<div class="small" style="margin-top:6px">${plural(its.length, 'other film')} ${its.length === 1 ? 'is' : 'are'} in no plan yet. <button class="ghost small" data-choice-more>Plan ${its.length === 1 ? 'it' : 'them'} too</button></div>`;
    return h + after + `<div id="rcmsg" class="small" role="status"></div></div>`;
  }
  if (!its.length && dnwN && !left && !other.length) return h + `<div class="small">You said these fixes do not work on ${esc(device().name)}: ${dnw.map(g => esc(g.label)).join('; ') || plural(dnwN, 'film')}. <a href="#/devices">Devices → clear it</a> to offer them again.</div></div>`;
  if (!its.length) return h + `<div class="small"><b>Nothing can be planned yet.</b></div>${after}</div>`;
  if (CHOICE.step) return h + choiceStep(test.length, its.length, all.length, extra) + `<div id="rcmsg" class="small" role="status"></div></div>`;
  const sp = spaceFor(itemSpots(all), c), fits = sp && sp.short ? ` — about ${sp.fit} of ${plural(sp.n, 'film')} fit` : '';
  h += shortHTML(sp, 'the copies');
  h += `<button data-choice="test_first"${test.length ? '' : ' data-all-confirmed="1"'}>${test.length ? `Try on ${plural(test.length, 'film')} first (recommended)` : `Fix the ${plural(its.length, 'film')} — every kind is confirmed on this TV${fits}`}</button>`;
  if (test.length) h += `<div class="small" style="margin-top:6px">One full film per kind is fixed first, so you can watch it on ${esc(device().name)}: ${test.map(k => esc(k.label)).join('; ')}. The other films of a kind wait for your answer; a copy that is right stays.</div>`;
  if (conf.length) h += `<div class="small ok" style="margin-top:6px">Already confirmed on this TV, no test needed — they go straight to the night queue: ${conf.map(k => `${esc(k.label)} (${plural(k.films, 'film')})`).join('; ')}.</div>`;
  if (dnwN) h += `<div class="small warn" style="margin-top:6px">Not offered — you said it does not work on this TV: ${dnw.map(g => esc(g.label)).join('; ') || plural(dnwN, 'film')}. <a href="#/devices">Devices → clear it</a> to offer it again.</div>`;
  if (test.length) h += `<div style="margin-top:14px"><button class="outline strong" data-choice="untested">Fix everything without a test${fits}</button><div class="mut small" style="margin-top:4px">${esc(RISKNOTE(extra))}</div></div>`;
  return h + after + `<div id="rcmsg" class="small" role="status"></div></div>`;
}
// The second step: when. A test may start now under the idle rule; fixing without a test runs tonight or now when idle.
function choiceStep(tests, planned, all, extra) {
  if (CHOICE.step === 'test_first' && tests) return `<div><b>Try on ${plural(tests, 'film')} first.</b> When?</div>
    <div class="row" style="margin-top:8px"><button data-when="now">Start the test now</button><button class="outline strong" data-when="tonight">Tonight instead</button><button class="ghost" data-choice-back>Back</button></div>
    <div class="mut small" style="margin-top:4px">Now: it starts as soon as nothing plays on your media server and outside your breaks, if the disk has room. Tonight: in your fix hours.</div>`;
  const what = CHOICE.step === 'untested' ? `<div><b>Fix everything without a test</b> (${plural(all, 'film')}). Nothing is remembered as confirmed for this TV.</div><div class="mut small">${esc(RISKNOTE(extra))}</div>`
    : `<div><b>Fix the ${plural(planned, 'film')}.</b> When?</div>`;
  return what + `<div class="row" style="margin-top:8px"><button data-when="tonight">Tonight, in your fix hours</button><button class="outline strong" data-when="now">Now, when the server is idle</button><button class="ghost" data-choice-back>Back</button></div>`;
}
// The plan proposal (POST /plans): mode test_first (tests now or tonight, the kinds confirmed already
// tonight — or when chosen, if every kind is confirmed and nothing is tested) or untested.
function planBody(rep, mode, at) {
  const b = {device: device().id, report_id: rep.id, mode, idempotency_key: CHOICE.key};
  if (mode === 'test_first') Object.assign(b, {when: CHOICE.allConfirmed ? at : 'tonight', test_when: at}); else b.when = at;
  return b;
}
// What the plan just made does next, in words.
function proposedWords(p) {
  const its = p.items || [], tests = its.filter(i => i.test).length, held = its.filter(i => i.state === 'held').length;
  const open = (p.decisions || []).filter(x => x.state === 'open'), out = (p.refused || []).length;
  // The server leaves out films it cannot take (no finished analysis, for one): an empty plan says so.
  if (!its.length) return `<span class="warn">No film could go into this plan, so nothing will run.</span>${out ? ` ${plural(out, 'film')} left out — the plan says why.` : ' Analyse the films first (Library), then check again.'} <a href="${planHref(p.id)}">See the plan →</a>`;
  let t = `Plan made for ${devName(p.device_id)}: ${plural(its.length, 'film')}.`;
  if (tests) t += ` ${plural(tests, 'test film')} first; ${plural(held, 'film')} wait for your answer.`;
  if (out) t += ` ${plural(out, 'film')} left out — the plan says why.`;
  t += open.length ? ` <a class="warn" href="${decisionHref(open[0].id)}"><b>Needs you: ${esc(dkind(open[0]))} →</b></a>` : ' Nothing more is needed from you now.';
  return t + ` <a href="${planHref(p.id)}">See the plan →</a>`;
}
function wireChoice(v, rep, again) {
  const msg = () => $('#rcmsg');
  v.querySelectorAll('button[data-choice]').forEach(b => b.onclick = () => {
    CHOICE = {rep: rep.id, step: b.dataset.choice, allConfirmed: !!b.dataset.allConfirmed, key: 'web-' + rep.id + '-' + b.dataset.choice + '-' + Date.now().toString(36)}; again();
  });
  v.querySelectorAll('button[data-choice-back]').forEach(b => b.onclick = () => { CHOICE = {}; again(); });
  v.querySelectorAll('button[data-choice-more]').forEach(b => b.onclick = () => { CHOICE = {rep: rep.id, more: true}; again(); });
  v.querySelectorAll('button[data-when]').forEach(b => b.onclick = async () => {
    v.querySelectorAll('#choice button').forEach(x => x.disabled = true);
    const mode = CHOICE.step === 'untested' ? 'untested' : 'test_first';
    try {
      const p = await api('/plans', {method: 'POST', json: planBody(rep, mode, b.dataset.when)});
      CHOICE = {}; await loadJobs();
      $('#choice').innerHTML = `<div class="banner ok small">${proposedWords(p)}</div>`;
    } catch (e) { v.querySelectorAll('#choice button').forEach(x => x.disabled = false); msg().className = 'bad small'; msg().textContent = e.message; }
  });
  const ran = $('#ranalyse');
  if (ran) ran.onclick = async () => {
    ran.disabled = true;
    try {
      const q = await api('/analyses', {method: 'POST', json: {report_id: rep.id}});
      $('#ranmsg').innerHTML = `Queued ${Number(q.queued) || 0}${q.refused.length ? `; ${q.refused.length} could not be read — see Activity` : ''}. Activity shows how far it is; once they are read, <button id="rlook" class="ghost small" type="button">Look again</button> asks the server what a plan would take now.`;
      $('#rlook').onclick = async () => { const gen = routeGen; try { await reloadReport(rep.id); } catch (e) { S.report = null; } if (gen === routeGen) route(); };
    } catch (e) { ran.disabled = false; $('#ranmsg').className = 'bad small'; $('#ranmsg').textContent = e.message; }
  };
  const rgo = $('#rgo'); if (rgo) rgo.onclick = async () => { rgo.disabled = true; try { await newReport(); route(); } catch (e) { rgo.disabled = false; alertCard(e); } };
}
// The two plans the choice would make, as the server builds them (dry_run: nothing is stored, no
// decision opens): test first, and everything without a test. null when there is no choice to make.
async function dryPlans(rep, c) {
  if (!reportGroups(rep).groups.some(g => g.sec === 'copy') || choiceBlocked(rep, c)) return null;
  const ask = mode => api('/plans', {method: 'POST', json: Object.assign(planBody(rep, mode, 'tonight'), {idempotency_key: undefined, dry_run: true})});
  try { const [test, untested] = await Promise.all([ask('test_first'), ask('untested')]); return {test, untested}; }
  catch (e) { return {error: e.message}; }
}
// The open plans of a device, newest first (GET /plans, one read per open state), or null when they
// cannot be read (a server without plans, an agent's token).
async function openPlansFor(devId) {
  if (!devId) return [];
  try {
    const ls = await Promise.all(['proposed', 'approved', 'running'].map(st => api('/plans?state=' + st + '&limit=200')));
    return ls.flatMap(l => l.plans || []).filter(p => p.device_id === devId).sort((a, b) => String(b.created_at).localeCompare(String(a.created_at)));
  } catch (e) { return null; }
}
// #/report: "here is what we found", then the choice.
screens.report = async v => {
  const gen = routeGen; // every write below is for this opening only
  v.innerHTML = `<h1>What we found</h1><div id="rbody" class="card mut">Loading…</div>`;
  let rep; try { rep = await latestReport(); } catch (e) { if (gen === routeGen) $('#rbody').outerHTML = noServer(e); return; }
  if (gen !== routeGen) return;
  if (!rep) { $('#rbody').outerHTML = `<div class="card"><p>No check yet for this device.</p>${checkCard({source: 'saved'}, null)}</div>`; wireCheck(); return; }
  const c = await homeContext();
  if (gen !== routeGen) return;
  if (CHOICE.rep !== rep.id) CHOICE = {};
  const [dry, open] = await Promise.all([dryPlans(rep, c), rep.device_id === (device() || {}).id ? openPlansFor(rep.device_id) : []]);
  if (gen !== routeGen) return;
  const held = heldByPlans(open);
  const draw = () => {
    const gs = reportGroups(rep, held);
    let h = `<p class="sub">For ${deviceWords()} · ${plural(rep.summary.files || 0, 'file')} · checked ${esc(when(rep.created_at))}</p>`;
    h += hdr10PlusNote() + connNotes(rep);
    h += gs.groups.length ? groupsHTML(gs, c) + choiceHTML(rep, c, gs, dry, open)
      : `<div class="card">Nothing to fix for this device.${gs.fixed ? ` ${fixedWords(gs)} — see Activity.` : ''}${open && open.length ? openPlansHTML(open) : ''}</div>`;
    $('#rbody').outerHTML = `<div id="rbody">${h}</div>`;
    wireChoice(v, rep, draw);
  };
  draw();
};

// ---- The one question (decision 2026-12-23-one-question-interface) -----------------------------
// "Replace the files your TV can't play?" is asked on the first run, on Home while it has no answer, and
// in Settings. GET/PUT /settings/replace holds it; one save, or nothing. QA is what is picked on the page.
let QA = {pick: '', torrents: '', msg: ''};
async function loadAnswer() { try { return await api('/settings/replace'); } catch (e) { return null; } }
const undoLimit = days => days ? `Undo lasts ${plural(days, 'day')}; then originals are deleted permanently.` : 'Originals are deleted at once and cannot come back.';
// Why "Yes" cannot be picked at all, as HTML; '' when it can.
function whyNoYes(rv) {
  const fx = (S.health || {}).fixes || {}, libs = rv.libraries || [];
  if (settingsOff()) return settingsOff();
  if (!libs.length) return 'No library folders are set. <a href="#/help?a=h-libraries">How to set them</a>';
  if (!fx.on) return offLine('Fixing', fx.off, FOFF, 'h-fixes');
  return libs.every(l => l.blocked) ? 'Your folders cannot replace files.' : '';
}
const blockedHTML = rv => {
  const bad = (rv.libraries || []).filter(l => l.blocked);
  return bad.length ? `<details class="small mut"><summary>${bad.length === rv.libraries.length ? 'Why' : `${plural(bad.length, 'folder')} will only be listed`}</summary>${bad.map(l => `<div><code>${esc(l.root)}</code> ${esc(l.why)}</div>`).join('')}</details>` : '';
};
const optHTML = (name, value, on, off, label, helper) => `<label class="opt"><input type="radio" name="${name}" value="${value}" ${on ? 'checked' : ''} ${off ? 'disabled' : ''}><span><b>${label}</b>${helper ? `<small>${helper}</small>` : ''}</span></label>`;
function questionHTML(rv, {save = 'Finish', back = '', now = ''} = {}) {
  if (!rv) return `<h2>Replace the files your TV can't play?</h2><p class="bad">The answer could not be read.</p>`;
  const no = whyNoYes(rv), e = rv.expired || {}, yes = QA.pick === 'yes';
  let h = `<h2>Replace the files your TV can't play?</h2><p class="mut">We make verified lossless copies. ${undoLimit(rv.undo_days)}</p><div role="radiogroup" aria-label="Replace the files your TV can't play?">` +
    optHTML('q', 'yes', yes, no, 'Yes, replace files', no || 'You check one test film per kind of problem; the rest follow by themselves.') +
    optHTML('q', 'no', QA.pick === 'no', settingsOff(), 'No, list only', 'Nothing on disk is copied, moved or deleted.') + '</div>';
  if (yes && rv.ask_torrents) h += `<h3>Do torrents download straight into these folders?</h3><div class="pair2" role="radiogroup" aria-label="Do torrents download straight into these folders?">` +
    optHTML('qt', 'no', QA.torrents === 'no', '', 'No') + optHTML('qt', 'yes', QA.torrents === 'yes', '', 'Yes') + '</div>';
  if (yes && QA.torrents === 'yes' && rv.ask_torrents) h += '<p class="mut">Torrent files must stay, so those folders are only listed.</p>';
  if (yes && e.count) h += `<p class="bad" id="qexp">${plural(e.count, 'older original')} (${gb(e.bytes)}) may be deleted at once.</p>`;
  if (yes || (no && !settingsOff())) h += blockedHTML(rv);
  if (now === 'custom') h += '<p class="mut">Now: custom, per library. Saving here replaces that.</p>';
  // The same yes again is worth saving when it answers something new.
  const ready = (QA.pick !== now || (yes && (rv.ask_torrents || e.count))) && (QA.pick === 'no' || (yes && (!rv.ask_torrents || QA.torrents)));
  return h + `<div class="acts">${back ? `<a class="btn ghost" href="${back}">Back</a>` : ''}<button id="qsave" ${ready && !settingsOff() ? '' : 'disabled'}>${save}</button></div><p id="qmsg" class="bad" role="alert">${esc(QA.msg)}</p>`;
}
// Draws the question into box and saves it; saved(view) runs after the server has it.
function askQuestion(box, rv, opts, saved) {
  const draw = () => {
    box.innerHTML = questionHTML(rv, opts);
    box.querySelectorAll('input[name="q"]').forEach(r => r.onchange = () => { QA = {pick: r.value, torrents: QA.torrents, msg: ''}; draw(); focusOn('q', r.value); });
    box.querySelectorAll('input[name="qt"]').forEach(r => r.onchange = () => { QA.torrents = r.value; QA.msg = ''; draw(); focusOn('qt', r.value); });
    const b = box.querySelector('#qsave'); if (!b) return;
    b.onclick = async () => {
      b.disabled = true; b.textContent = 'Saving…';
      const json = {answer: QA.pick};
      if (QA.pick === 'yes') {
        if (rv.ask_torrents) json.torrents_in_library = QA.torrents === 'yes';
        json.expired_shown = (rv.expired || {}).count || 0;
      }
      try { const v = await api('/settings/replace', {method: 'PUT', json}); QA = {pick: '', torrents: '', msg: ''}; await saved(v); return; }
      catch (e) { QA.msg = e.message; }
      // What it was asked about may have changed: read it again and let the person answer that.
      rv = (await loadAnswer()) || rv; draw();
    };
  };
  const focusOn = (n, val) => { const el = box.querySelector(`input[name="${n}"][value="${val}"]`); if (el) el.focus(); };
  draw();
}

// ---- First run ----------------------------------------------------------------------------------
// Four screens: the account (index.html, before this draws), the media server, the device, the question.
// Every step is state the server holds, so it resumes at the first one not done, in any browser.
const WSTEPS = ['Account', 'Media server', 'Device', 'Files'];
const deviceStepDone = () => S.devicesKept ? !!device() : deviceChosen();
// The owner's visit to Home before a media server is connected starts here.
const firstRunDue = ms => !!S.settings && S.me.role === 'owner' && ms.source === 'none' && ms.editable !== false;
// The next step; its address may be the one already open.
const wizardAt = n => { const h = '#/setup?s=' + n; if (location.hash === h) route(); else location.hash = h; };
let WIZCONN = ''; // the name the media server gave, said once on the next step
screens.setup = async v => {
  const gen = routeGen; // a slow step must not draw over another screen
  const q = new URLSearchParams(location.hash.split('?')[1] || '');
  v.innerHTML = `<div class="onb-card mut">Loading…</div>`;
  if (S.me.role !== 'owner') { v.innerHTML = `<div class="onb-card">${settingsOff()}</div>`; return; }
  await loadDevices();
  const ms = S.settings ? S.settings.media_server : {source: 'none'}, open = ms.source === 'none' ? 1 : !deviceStepDone() ? 2 : 3;
  // An earlier step may be opened again; a later one only once the steps before it are done.
  const at = Math.max(1, Math.min(q.has('s') ? Math.floor(+q.get('s')) || 1 : open, open));
  const body = at === 1 ? wizServer() : at === 2 ? await wizDevice() : '', rv = at === 3 ? await loadAnswer() : null;
  if (gen !== routeGen) return;
  v.innerHTML = `<div class="onb-prog" aria-label="Step ${at + 1} of ${WSTEPS.length}">${WSTEPS.map((s, i) => `<i class="${i <= at ? 'on' : ''}"></i>`).join('')}</div><section class="onb-card" id="wstep" aria-label="${WSTEPS[at]}">${body}</section>`;
  if (at === 1) wireServer(() => screens.setup(v), r => { WIZCONN = r.connected_to || ''; wizardAt(2); });
  if (at === 2) wireWizDevice();
  if (at === 3) askQuestion($('#wstep'), rv, {back: '#/setup?s=2'}, () => { location.hash = '#/home'; });
};
// 2) The media server: its kind, address and key, tested before they are saved.
function wizServer() {
  const m = S.settings.media_server;
  return `<h2>Connect your media server</h2><p class="mut">Enter your Jellyfin, Emby or Plex address and API token.</p>${serverFields('Connect')}` +
    (m.source !== 'none' && !S.kindPick ? '<p><a href="#/setup?s=2">Keep the current one</a></p>' : '');
}
// The tested-setups table on Devices: one row per catalogue profile, as GET /profiles serves it
// (server, device, app, status from the profile's own verified and checked_on). Profile text is data: esc.
const SETUPS_WORDS = 'A row tested on one device is a forecast for yours until playback there confirms it.';
function setupsHTML() {
  const rows = S.setups || [];
  if (!rows.length) return `<div class="mut small">No device profiles are loaded.</div>`;
  const status = r => r.verified ? `<span class="ok">Verified${r.checked_on ? ' (checked ' + esc(r.checked_on) + ')' : ''}</span>` : '<span class="warn">Tested on one device</span>';
  return `<table class="tbl small"><tr><th>Server</th><th>Device</th><th>App</th><th>Status</th></tr>` +
    rows.map(r => `<tr><td>${esc(r.server)}</td><td>${esc(r.device)}</td><td>${esc(r.app)}${r.app_version ? ' ' + esc(r.app_version) : ''}</td><td>${status(r)}</td></tr>`).join('') +
    `</table><div class="mut small" style="margin-top:6px">${SETUPS_WORDS}</div>`;
}
// 3) The device: a player the media server has seen, or a TV profile, so that a server with no viewing
// history works too. Its name is taken from the choice; Devices renames it.
async function wizDevice() {
  const d = device(), conn = WIZCONN ? `<p class="ok" id="wconn" role="status">✓ Connected to ${esc(WIZCONN)}</p>` : '';
  if (!S.devicesKept) return `<h2>Which device do you watch on?</h2><p class="mut">Choose its profile on <a href="#/devices">Devices</a>.</p>`;
  try { S.players = (await api('/players')).players || []; } catch (e) {}
  await loadKnown();
  return `${conn}<h2>Which device do you watch on?</h2><p class="mut">Pick from devices seen on your server, or choose a TV profile.</p>
    <label for="wplayer">Device</label><select id="wplayer"></select>
    <div id="wprofbox" class="hide"><label for="wprof">Closest TV profile</label><select id="wprof">${profileOptions('')}</select></div>
    <div class="acts"><a class="btn ghost" href="#/setup?s=1">Back</a><button id="wdev" ${d ? '' : 'disabled'}>Continue</button></div><p id="wmsg" class="bad" role="alert"></p>`;
}
function wireWizDevice() {
  const sel = $('#wplayer'), prof = $('#wprof'), b = $('#wdev'), d = device();
  if (!b) return;
  const seen = (S.players || []).filter(p => p.last_seen && p.state !== 'not_mine' && !deviceOf(p.id)), {recent, older} = splitKnown(unboundKnown());
  const players = seen.concat(recent, older);
  // Player and app names are untrusted: Option sets them as text, an optgroup's label is a property.
  sel.append(d ? new Option(d.name, 'keep') : new Option('Choose…', ''));
  const group = (label, list, opt) => {
    if (!list.length) return;
    const g = document.createElement('optgroup'); g.label = label;
    for (const x of list) g.append(opt(x));
    sel.append(g);
  };
  const player = p => new Option(`${p.device || 'unnamed device'} — ${p.client || 'app'}`, 'p:' + p.id);
  group('Seen on your server', seen.concat(recent), player);
  group('TV profiles', offeredProfiles(), q => new Option(q.name, 't:' + q.id));
  group('Older devices', older, player);
  prof.prepend(new Option('Choose…', '', true, true));
  const chosen = () => {
    const val = sel.value, p = val.startsWith('p:') ? players.find(x => x.id === val.slice(2)) : null;
    if (val.startsWith('t:')) { const q = S.profiles.find(x => x.id === val.slice(2)); return {name: q.name.replace(/ \((built-in|external) player\)$/, ''), profile_id: q.id}; }
    if (!p) return null;
    const pid = p.profile_id || p.suggested_profile;
    return {name: [fitDevName(p.device), fitDevName(p.client)].filter(Boolean).join(' — '), known: !!pid && S.profiles.some(q => q.id === pid), profile_id: pid || '', player_ids: [p.id]};
  };
  const look = () => {
    const c = chosen(), ask = !!c && c.player_ids && !c.known;
    $('#wprofbox').classList.toggle('hide', !ask);
    b.disabled = !(sel.value === 'keep' || (c && (!ask || prof.value)));
  };
  sel.onchange = prof.onchange = look;
  b.onclick = async () => {
    WIZCONN = '';
    if (sel.value === 'keep') { wizardAt(3); return; }
    const c = chosen(), json = {name: uniqueDevName(fitDevName(c.name)) || 'Device', profile_id: c.player_ids && !c.known ? prof.value : c.profile_id};
    if (c.player_ids) json.player_ids = c.player_ids;
    b.disabled = true; b.textContent = 'Saving…';
    try {
      const made = await api('/devices', {method: 'POST', json});
      // Chosen again after Back: the new one is the device every page is about.
      if (d && made && made.id) await api('/devices/' + encodeURIComponent(made.id), {method: 'PUT', json: {default: true}});
      S.report = null; await loadDevices(); wizardAt(3);
    } catch (e) { $('#wmsg').textContent = e.message; b.disabled = false; b.textContent = 'Continue'; }
  };
}
// PLAYDOCARR_PATH_MAP as the container has it (server prefix → prefix here), longest server prefix first.
function pathMapOf() {
  const v = (((S.settings || {}).installation || []).find(x => x.env === 'PLAYDOCARR_PATH_MAP') || {}).value || '';
  return v.split(';').map(e => e.trim()).filter(Boolean).map(e => { const i = e.indexOf('='); return i > 0 ? [e.slice(0, i), e.slice(i + 1)] : null; })
    .filter(Boolean).sort((a, b) => b[0].length - a[0].length);
}
// A media-server path as this service would look for it (a hint: the service checks each file itself).
function mapLocal(p, map) {
  for (const [srv, loc] of map) {
    const s = srv.replace(/[\\/]+$/, '');
    if (p === s || p.startsWith(s + '/') || p.startsWith(s + '\\')) return loc.replace(/\/+$/, '') + p.slice(s.length).replace(/\\/g, '/');
  }
  return p;
}
const underDir = (p, root) => { const r = root.replace(/\/+$/, ''); return p === r || p.startsWith(r + '/'); };
// The first file the media server names outside this service's folders, when most of them are: the paths
// differ, and nothing can be read or fixed. Only paths are compared, not whether the files are there.
function pathsApart(rep, roots) {
  const paths = ((rep || {}).results || []).map(x => (x.file || {}).path).filter(Boolean), map = pathMapOf();
  const out = roots.length ? paths.filter(p => !roots.some(r => underDir(mapLocal(p, map), r))) : [];
  return out.length * 2 > paths.length ? out[0] : '';
}
// Jellyfin's forecast, a switch in Settings (decision 2026-12-11-forecast-default-off-offered): off until the owner
// says yes. Settings → Schedule & storage carries the same switch with the same words.
const FORECAST_QUESTION = 'Ask Jellyfin how each file would play on your player?';
const FORECAST_ABOUT = "The service asks Jellyfin's own dry run, inside the work window, one question every few seconds; no film is streamed. It is the stronger evidence: with it on, a fix for a player waits for Jellyfin's answer or for the film being played there.";
// A connected media server without a dry run (settings.media_server.capabilities.dry_run false: Emby, Plex).
const noDryRun = () => { const ms = (S.settings || {}).media_server || {}; return ms.source !== 'none' && !!ms.capabilities && ms.capabilities.dry_run === false; };
// Why the forecast switch cannot be changed on this page, as HTML; '' when it can.
const forecastLocked = fc => [
  noDryRun() ? `Only Jellyfin has a dry run this service can ask; ${esc(kindName(S.settings.media_server.kind))} is never asked.` : '',
  fc.set_by === 'environment' ? `Set by the environment: <code>PLAYDOCARR_FORECAST=${fc.enabled ? 'on' : 'off'}</code> decides this. Remove the variable and restart the service to change it here.` : '',
].filter(Boolean).join(' ');
// ---- Library ----------------------------------------------------------------------
// Library (was Files; design product-surface-v1 §2): every file of a device's latest report, filtered
// by device, verdict, fix type and seeding hold, searched by title or path, LIBPAGE to a page. The
// filters live in the address (#/library?d=&v=&r=&h=&q=&p=), so Home's verdict rows and sent links
// open a filtered list. Files picked with their boxes go to the batch bar: "Analyse" and "Make a plan
// for these N" (a test-first plan through POST /plans; its lossy preview stays per file in the plan).
const LIBPAGE = 50;
let LIB = null; // {d, v, r, h, q, p, sel: Set of source ids, msg: [class, escaped html]}
const libState = q => ({d: q.get('d') || '', v: q.get('v') || 'attention', r: q.get('r') || '', h: q.get('h') || '', q: q.get('q') || '',
  p: Math.max(0, Math.floor(+q.get('p') || 1) - 1), sel: new Set(), msg: null});
function libHash(L) {
  const q = new URLSearchParams();
  for (const k of ['d', 'v', 'r', 'h', 'q']) if (L[k] && !(k === 'v' && L[k] === 'attention')) q.set(k, L[k]);
  if (L.p) q.set('p', String(L.p + 1));
  const s = q.toString();
  return '#/library' + (s ? '?' + s : '');
}
// The device the Library shows: the one its filter names, else the current one (null: none named yet).
const libDevice = () => (LIB && LIB.d && S.devices.find(x => x.id === LIB.d)) || device();
// The newest report for a device: the current device's through latestReport, another's from the list.
async function deviceReport(d) {
  const cur = device();
  if (!d || !cur || d.id === cur.id) return latestReport();
  const row = ((await api('/reports')).reports || []).find(r => r.device_id === d.id && r.profile_id === d.profile_id);
  return row ? api('/reports/' + encodeURIComponent(row.id)) : null;
}
async function checkDevice(d) {
  const cur = device();
  return !d || !cur || d.id === cur.id ? newReport() : api('/reports', {method: 'POST', json: {device_id: d.id}});
}
screens.library = async v => {
  const q = new URLSearchParams(location.hash.split('?')[1] || ''), gen = routeGen;
  LIB = libState(q);
  v.innerHTML = `<h1>Library</h1><div id="fbody" class="card mut">Loading…</div>`;
  await loadDevices();
  const d = libDevice();
  let rep;
  try { rep = await deviceReport(d); } catch (e) { $('#fbody').outerHTML = noServer(e); return; }
  if (!rep) {
    $('#fbody').outerHTML = `<div id="fbody">${libDeviceRow(d)}<div class="card"><p>No check yet for this device.</p><button id="go">Check my library</button><div id="gomsg" class="mut"></div></div></div>`;
    wireLibDevice();
    const go = $('#go'); go.onclick = async () => {
      go.disabled = true; go.textContent = 'Checking…';
      try { await checkDevice(d); route(); } catch (e) { $('#gomsg').textContent = e.message; go.disabled = false; go.textContent = 'Check my library'; }
    };
    return;
  }
  await loadJobs();
  if (gen !== routeGen) return; // another screen opened meanwhile
  renderFiles(rep, d);
};
// The device filter: every kept device by name (names are untrusted: Option sets text). Picking one
// shows its latest report; the current device (header) does not change.
function libDeviceRow(d) {
  if (S.devices.length < 2) return `<p class="sub">For <a href="#/devices">${deviceWords()}</a>.</p>`;
  return `<div class="row" style="margin:6px 0"><label for="fdev" class="inl">Device</label><select id="fdev"></select><span class="mut small">${d && device() && d.id !== device().id ? 'Not the current device: Make a plan proposes for this one.' : ''}</span></div>`;
}
function wireLibDevice() {
  const sel = $('#fdev'); if (!sel) return;
  const d = libDevice();
  for (const x of S.devices) sel.append(new Option(x.name + (x.is_default ? ' (current)' : ''), x.id, false, !!d && x.id === d.id));
  sel.onchange = () => { LIB = Object.assign(libState(new URLSearchParams()), {d: sel.value === (device() || {}).id ? '' : sel.value}); location.hash = libHash(LIB); };
}
// Films whose original stays because it may still be seeding (GET /originals, the owner's), by
// source id; null when not known, with why the filter is off.
const seedingOf = () => ORIGS && !ORIGS.closed ? new Set((ORIGS.waiting || []).filter(k => k.hold === 'seeding').map(k => k.source_id)) : null;
// While deleting originals is not offered, a seeding hold means nothing: the filter is not shown at all.
const seedingHidden = () => S.me.role === 'owner' && !!ORIGS && !!ORIGS.closed;
const seedingOff = () => S.me.role !== 'owner' ? 'Only the owner sees which originals are held while seeding.'
  : !ORIGS ? 'The list of kept originals could not be read.' : '';
// A route the server chose for a file (its choice: recommended, alternative; a plan item's alternative),
// in the page's words: the route's label, then what it does as the server said it. The page never ranks
// remedies itself. A profile 7 conversion whose file analysis has answered says lossless or lossy.
const ROUTE = {advice: 'No conversion needed', lossless: 'Lossless fix', needs_analysis: 'Fix depends on file analysis',
  lossy: 'Lossy — needs your approval', additive: 'Adds a compatible track'};
function routeHTML(x, rt) {
  if (!rt) return '';
  const f = x && rt.class === 'needs_analysis' ? (x.findings || []).find(f => f.code === rt.finding) : null;
  const w = f ? remedyOf(x, f) : null;
  if (w && w !== REMEDY.needs_analysis) return `${w[1]} — ${esc(w[2])}`;
  return ROUTE[rt.class] ? `${ROUTE[rt.class]} — ${esc(rt.words)}` : esc(rt.words || rt.class);
}
// The expanded row's verdict part: recommended action, alternative, and what is
// not known — only when it changes the verdict: a finding that says the profile
// does not know, and, on a "Not known yet" file, the lanes nobody compared. The
// subtitles lane is never checked and never changes a verdict, so it is not
// listed on every file; the well above still shows it.
function unknownsOf(x) {
  const fs = x.findings || [];
  const lanes = x.verdict === 'unknown' ? lanesOf(x).filter(l => l.state === 'unchecked' && l.label !== 'Subtitles') : [];
  return fs.filter(f => UNKNOWN_CODE(f.code)).map(said)
    .concat(lanes.map(l => l.label + ': ' + (l.value === 'no data' ? l.value : 'not compared')));
}
// The recommendation, its alternative and what else stops direct play come from the server (x.choice,
// diagnose.Choose); a result without one says so rather than guessing.
function adviceHTML(x) {
  const c = x.choice, fs = x.findings || [], unknown = unknownsOf(x);
  const alt = !c ? '' : c.alternative ? routeHTML(x, c.alternative) : c.recommended.class === 'none' ? 'none needed' : 'none';
  const also = c && (c.also || []).length ? `<div class="small"><b>Also stops direct play:</b> ${c.also.map(code => { const f = fs.find(f => f.code === code); return esc(f ? said(f) : code); }).join('; ')}</div>` : '';
  return `<div class="small" style="margin-top:8px"><b>Recommended:</b> ${c ? routeHTML(x, c.recommended) : 'not known: the server sent no recommendation for this file'}</div>` +
    (c ? `<div class="small"><b>Alternative:</b> ${alt}</div>` : '') + also +
    (unknown.length ? `<div class="small"><b>Not known:</b> ${unknown.map(esc).join('; ')}</div>` : '');
}
// Where the verdict comes from: the evidence line, then the device profile behind it.
function sourceHTML(x) {
  const p = x.provenance || {};
  const src = p.tier === TIER_OBSERVED_THIS_FILE ? 'seen playing this file on the device' : p.source ? esc(p.source) + (p.verified ? ' (verified profile)' : ' (profile tested on one device)') : '';
  return evidenceHTML(x.evidence) + (src ? `<div class="small mut"><b>Evidence from:</b> ${src}${p.checked_on ? ', ' + esc(p.checked_on) : ''}</div>` : '');
}
// The actions of a file's copy, in its expanded row: undo, "Delete original" (or why it is not
// offered), and "Something was wrong" (or why it is not offered) on a published copy.
function copyActions(fx) {
  if (!fx) return '';
  const h = undoHTML(fx) + origHTML(fx) + origClosed(fx) + problemHTML(fx);
  return h ? `<div class="f"><b>The copy</b> <a class="small" href="#/activity?t=history&a=fx-${esc(fx.id)}">History →</a>${h}</div>` : '';
}
function noServer(e) {
  return e.code === 'no_media_server'
    ? `<div class="card banner">No media server is connected yet. <a href="#/settings?a=s-server">Connect it in Settings</a>.</div>`
    : `<div class="card banner bad">${esc(e.message)}</div>`;
}
// The remedy to show for one finding: a profile 7 file whose fix waited for
// analysis takes what the analysis found, even before the next check.
function remedyOf(x, f) {
  if (f.code === 'dv_profile_7' && f.remedy === 'needs_analysis') {
    const a = bySource((S.analyses || {}).analyses)[x.file.source_id] || {};
    if (a.state === 'done' && a.loss === 'lossless') return ['ok', 'Lossless fix', 'File analysis found no picture data that the copy would lose.'];
    if (a.state === 'done' && a.loss === 'lossy') return ['warn', 'Lossy — needs your approval', LOSS.lossy[1] + '.'];
  }
  return REMEDY[remKey(f.remedy)];
}
// The four fixed lanes of one file result, for the well on Library. A lane breaks
// when a finding names it and the result still says it will not play (or plays
// with reduced quality); it is unchecked when there is no data, the profile does not
// know, or playback withdrew the finding; otherwise it is neutral — never a tick.
// Subtitles: the report carries no subtitle data, so that lane is never checked.
const LANE_OF = {container: 0, video_codec: 1, hdr_range_type: 1, dv_fallback: 1, dv_range_type: 1, no_video_info: 1, audio_codec: 2, audio_default_track: 2,
  not_known_container: 0, not_known_video_codec: 1, not_known_audio_codec: 2};
const CHANNELS = {1: '1.0', 2: '2.0', 6: '5.1', 8: '7.1'};
// Codec and container names as people write them; anything else as the server sent it.
const FMT = {mkv: 'MKV', mp4: 'MP4', m4v: 'M4V', avi: 'AVI', ts: 'MPEG-TS', m2ts: 'M2TS', webm: 'WebM', mov: 'MOV',
  hevc: 'HEVC', h265: 'HEVC', h264: 'H.264', avc: 'H.264', av1: 'AV1', vp9: 'VP9', mpeg2video: 'MPEG-2', mpeg4: 'MPEG-4', vc1: 'VC-1',
  truehd: 'TrueHD', eac3: 'E-AC-3', ac3: 'AC-3', dts: 'DTS', aac: 'AAC', flac: 'FLAC', opus: 'Opus', mp3: 'MP3', pcm_s24le: 'PCM', pcm_s16le: 'PCM'};
const fmt = v => FMT[String(v || '').toLowerCase()] || v || '';
// Findings that say the profile does not know, not that the device refuses.
const RANGE_BASE = {HDR10: 'HDR10', HDR10Plus: 'HDR10+', HLG: 'HLG', SDR: 'SDR'};
const DV_COMPAT_BASE = {1: 'HDR10', 2: 'SDR', 4: 'HLG', 6: 'HDR10'};
const UNKNOWN_CODE = c => c.startsWith('not_known_') || c === 'no_video_info' || c === 'dv_profile_unlisted';
// A file whose only findings say the device profile does not know is "not known yet", not a file
// that needs attention: nothing is wrong with it. Library's "Needs attention" leaves it out.
const NOT_KNOWN_ONLY = x => x.verdict === 'unknown' && (x.findings || []).length > 0
  && x.findings.every(f => f.code.startsWith('not_known_') || f.code === 'dv_profile_unlisted');
const ATTENTION = x => x.verdict !== 'direct_play_expected' && !NOT_KNOWN_ONLY(x);
// A finding's reason in Library's words: a "not known" one names the shown device instead of "this device".
// Plain text: every caller shows it through esc().
const said = f => {
  const s = plain(f.reason), name = (libDevice() || {}).name;
  return name && f.code.startsWith('not_known_') ? s.replace('whether this device plays', 'whether ' + name + ' plays') : s;
};
// Only a result that still says "will not play" or "reduced quality" breaks a lane. A
// withdrawn result (playback contradicted the forecast: verdict unknown, remedies
// cleared) keeps its old findings for the reader, so their lanes read as unchecked.
const BREAKING = {will_not_direct_play: true, plays_with_reduced_quality: true};
function lanesOf(result) {
  const file = result.file || {}, v = file.video, audio = file.audio || [], fs = result.findings || [];
  const a = audio.find(t => t.default) || audio[0];
  const dv = v && v.dv_profile ? 'Dolby Vision ' + v.dv_profile + (v.dv_enhancement_layer ? ' + enhancement layer' : '') : '';
  // A Dolby Vision file also names the base layer a player falls back to: from the
  // range label (DOVIWithHDR10, DOVIWithHDR10Plus, ...) or else the compatibility id.
  const base = dv ? RANGE_BASE[String(v.range || '').replace(/^DOVI(With)?/, '')] || DV_COMPAT_BASE[v.dv_compat_id] || '' : '';
  const lanes = [
    {label: 'Container', value: fmt(file.container), state: file.container ? 'neutral' : 'unchecked'},
    {label: 'Video · HDR', value: v ? [fmt(v.codec), dv || v.range, base && base + ' base'].filter(Boolean).join(' · ') : '', state: v ? 'neutral' : 'unchecked'},
    {label: 'Audio', value: a ? [fmt(a.codec), CHANNELS[a.channels] || (a.channels ? a.channels + ' ch' : '')].filter(Boolean).join(' ') : '', state: a ? 'neutral' : 'unchecked'},
    {label: 'Subtitles', value: 'not checked', state: 'unchecked'},
  ];
  // No video information: the rules stop there, so container and audio were never compared either.
  if (fs.some(f => f.code === 'no_video_info')) lanes.forEach(l => { l.state = 'unchecked'; });
  const breaks = BREAKING[result.verdict];
  for (const f of fs) {
    const i = f.code.startsWith('dv_profile_') ? 1 : LANE_OF[f.code];
    if (i === undefined || lanes[i].state === 'breaks') continue;
    lanes[i].state = breaks && !UNKNOWN_CODE(f.code) ? 'breaks' : 'unchecked';
  }
  for (const l of lanes) if (!l.value) l.value = 'no data';
  return lanes;
}
// The well under an expanded file: the lanes, then one line on where the verdict
// comes from. Files with no findings get none. "Seen" when the report says the
// device was seen playing this very file (provenance tier 1), an observed finding
// is present, or the evidence rests on observation.
const TIER_OBSERVED_THIS_FILE = 1;
function wellHTML(x) {
  if (!x.findings || !x.findings.length) return '';
  const seen = (x.provenance || {}).tier === TIER_OBSERVED_THIS_FILE || x.findings.some(f => f.code.startsWith('observed_')) || (x.evidence || {}).ground === 'observed';
  return `<div class="well"><div class="lanes">${lanesOf(x).map(l => `<div class="lane ${l.state}"><b>${esc(l.label)}</b><span>${esc(l.value)}</span></div>`).join('')}</div>
    <div class="prov ${seen ? 'seen' : 'pred'}">${seen ? 'seen in playback' : 'predicted from the device profile'}</div></div>`;
}
// What the verdict rests on, as one line, or '' (reports made with forecasts off).
const GROUND = {observed: ['ok', 'Seen on your device'], forecast: ['', "Jellyfin's forecast"], rules: ['', 'General rules only']};
const ORIGIN = {'client-report': "the app's own device report", catalogue: 'profile from the catalogue'};
const HDR = {kept: 'HDR is kept', sdr: 'HDR drops to SDR', unknown: 'HDR outcome not known'};
function evidenceHTML(e) {
  if (!e) return '';
  const g = GROUND[e.ground] || ['', e.ground], dated = (s, d) => s + (d ? ', ' + d : '');
  const parts = [e.checked || '', e.profile_origin ? dated(ORIGIN[e.profile_origin] || e.profile_origin, e.profile_date) : '',
    (e.reasons || []).join(', '), e.hdr ? HDR[e.hdr] || e.hdr : ''].filter(Boolean);
  return `<div class="small mut evidence"><span class="tag ${g[0]}">${esc(g[1])}</span> ${parts.map(esc).join(' · ')}</div>`;
}
// On a film kept as both, the way to its "Delete original" on Activity, with what it frees.
const origLink = f => { const k = origOf(f.id); return k ? ` <a class="small" href="#/activity?t=history&a=fx-${esc(f.id)}">Delete original (frees ${gb(k.frees_bytes)}) →</a>` : ''; };
// Where this file stands in the queues, as a short tag, or ''.
function jobTag(x, fixes, an) {
  const f = fixes[x.file.source_id], a = an[x.file.source_id];
  if (f) {
    if (f.state === 'undone') return isSrt(f) ? '<span class="tag">Subtitles removed — the film untouched</span>' : '<span class="tag">Copy undone — original kept</span>';
    if (f.regression) return `<span class="tag warn" title="${esc(f.regression.reason)}">Copy plays worse — ${undoable(f) ? 'undo it on' : 'see'} Activity</span>`;
    if (f.state === 'done' && origAway(f)) return '<span class="tag warn">Fixed, but the original may have moved — see Activity</span>';
    if (f.state === 'done' && f.result && f.result.replaced) return '<span class="tag ok">Fixed — the copy took the original\'s place</span>';
    if (f.state === 'done') return f.canary_state === 'waiting' ? '<span class="tag warn">Copy waits for your check</span>'
      : f.canary_state === 'failed' ? `<span class="tag warn">Copy did not play directly — ${undoable(f) ? 'undo it on' : 'see'} Activity</span>` : '<span class="tag ok">Fixed — copy added</span>' + origLink(f);
    if (f.state === 'failed') return '<span class="tag bad">Fix failed — see Activity</span>';
    if (f.state === 'refused') return '<span class="tag">Fix skipped — see Activity</span>';
    if (f.state === 'cancelled') return '<span class="tag">Fix cancelled — see Activity</span>';
    return '<span class="tag">' + (f.state === 'running' ? 'Fixing now' : 'Fix queued') + '</span>';
  }
  if (a && (a.state === 'queued' || a.state === 'running')) return '<span class="tag">' + (a.state === 'running' ? 'Being analysed' : 'Waiting for analysis') + '</span>';
  return '';
}
function renderFiles(rep, d) {
  const gen = routeGen;
  const L = LIB, sm = rep.summary, bv = sm.by_verdict || {}, by = sm.bytes_by_verdict || {};
  const pick = S.me.role !== 'read'; // a read token sees the list, but picks nothing for the batch bar
  let h = libDeviceRow(d) + `<div class="row" style="justify-content:space-between;margin:10px 0"><span class="mut small">Checked ${when(rep.created_at)} · ${sm.files} files</span><button id="go" class="ghost">Check again</button></div>`;
  h += hdr10PlusNote() + connNotes(rep) + `<div class="tiles" id="ftiles"></div>`;
  h += `<div class="card strip" id="strip"><div id="anstate">Checking file analysis…</div><div id="anmsg" class="mut small"></div><div id="fxstate">Checking fixes…</div><div id="fxmsg" class="mut small"></div>
    ${rep.profile.verified ? '' : `<div class="mut small">A forecast: what your device really plays overrides it.</div>`}</div>`;
  const seed = seedingOf(), noSeed = seedingHidden(), off = seed || noSeed ? '' : seedingOff();
  h += `<div class="row" style="margin:12px 0"><input id="fq" type="search" aria-label="Search title or path" placeholder="Search title or path" style="flex:1;min-width:180px" value="${esc(L.q)}">
    <select id="fv" aria-label="Verdict"><option value="attention">Needs attention</option><option value="all">Every file</option>${Object.keys(VERDICT).map(k => `<option value="${k}">${VERDICT[k][1]}</option>`).join('')}</select>
    </div><details class="more" ${L.r || L.h ? 'open' : ''}><summary>More filters</summary><div class="row"><select id="fr" aria-label="Fix type"><option value="">Any fix type</option>${Object.keys(REMEDY).map(k => `<option value="${k}">${REMEDY[k][1]}</option>`).join('')}</select>
    ${noSeed ? '' : `<select id="fh" aria-label="Seeding hold" ${off ? `disabled title="${esc(off)}" aria-describedby="fhwhy"` : ''}><option value="">Seeding: any</option><option value="seeding">Original held while seeding</option><option value="free">Not held</option></select>`}</div></details>
    ${off ? `<div id="fhwhy" class="mut small">Seeding filter: ${esc(off)}</div>` : ''}`;
  h += `<div id="batch"></div><div class="card" id="flist"></div>`;
  $('#fbody').outerHTML = `<div id="fbody">${h}</div>`;
  wireLibDevice();
  // A filter value from the address that names nothing here falls back to the first option.
  const setSel = (id, val) => { const s = $(id); s.value = val; if (s.value !== val) s.value = s.options[0].value; };
  if (!VERDICT[L.v] && L.v !== 'all') L.v = 'attention';
  setSel('#fv', L.v); setSel('#fr', L.r); L.r = $('#fr').value;
  if (seed) { setSel('#fh', L.h); L.h = $('#fh').value; } else L.h = '';
  const tiles = () => {
    $('#ftiles').innerHTML = Object.keys(VERDICT).map(k => `<button class="tile ${L.v === k ? 'sel' : ''}" data-v="${k}" aria-pressed="${L.v === k}"><b class="${VERDICT[k][0]}">${bv[k] || 0}</b>${VERDICT[k][1]}<div class="mut small">${gb(by[k])}</div></button>`).join('');
    document.querySelectorAll('button.tile[data-v]').forEach(b => b.onclick = () => { L.v = b.dataset.v === L.v ? 'attention' : b.dataset.v; $('#fv').value = L.v; again(true); });
  };
  const rowsNow = () => {
    const text = L.q.toLowerCase(), want = L.v;
    return rep.results.filter(x => (want === 'all' || (want === 'attention' ? ATTENTION(x) : x.verdict === want))
      && (!text || (x.file.title + ' ' + x.file.path).toLowerCase().includes(text))
      && (!L.r || x.findings.some(f => remKey(f.remedy) === L.r))
      && (!L.h || (L.h === 'seeding') === seed.has(x.file.source_id)));
  };
  const list = () => {
    const fixes = newestFix(), an = bySource((S.analyses || {}).analyses), want = L.v, rows = rowsNow();
    const pages = Math.max(1, Math.ceil(rows.length / LIBPAGE)); if (L.p >= pages) L.p = pages - 1;
    const shown = rows.slice(L.p * LIBPAGE, (L.p + 1) * LIBPAGE);
    // Rows the person opened stay open across a redraw (an answer below a button redraws the list).
    const open = new Set([...document.querySelectorAll('#flist details[open]')].map(e => e.dataset.src));
    const words = want === 'attention' ? ' that need attention' : want === 'all' ? '' : ' · ' + esc((VERDICT[want] || ['', want])[1]);
    // The files left out of "Needs attention" only because the profile does not know have their own filter;
    // the link counts what it opens: every "not known yet" row.
    const nk = want === 'attention' && rep.results.some(NOT_KNOWN_ONLY) ? rep.results.filter(x => x.verdict === 'unknown').length : 0;
    let o = `<div class="row small" style="justify-content:space-between;margin-bottom:6px"><span class="mut">${plural(rows.length, 'file')}${words}</span>${want === 'attention' ? (nk ? `<a href="${esc(libHash({d: L.d, v: 'unknown'}))}">${plural(nk, 'file')} not known yet</a>` : '') : '<a href="#/library">Show all that need attention</a>'}</div>`;
    if (pick && shown.length) o += `<label class="inl small"><input type="checkbox" id="selpage" ${shown.every(x => L.sel.has(x.file.source_id)) ? 'checked' : ''}>Pick the ${plural(shown.length, 'file')} on this page</label>`;
    if (!rows.length) o += want === 'attention' ? 'Nothing to fix for this device.' : 'No file here.';
    for (const x of shown) {
      const fx = fixes[x.file.source_id], id = esc(x.file.source_id);
      const fixed = isConfirmedCopy(fx);
      // The verdict is about the original; once a confirmed copy sits next to it, say so.
      const vv = fixed ? ['ok', 'Fixed copy beside it'] : (VERDICT[x.verdict] || ['', x.verdict]);
      const first = x.findings.find(f => REMEDY[remKey(f.remedy)]) || x.findings[0];
      const r = first ? remedyOf(x, first) : null;
      const why = first ? `<span class="why">${esc(said(first))}</span>${r ? ` <span class="tag ${r[0]}" title="${esc(r[2])}">${r[1]}</span>` : ''}` : '';
      const box = pick ? `<input type="checkbox" data-sel="${id}" aria-label="Pick ${esc(x.file.title)}" ${L.sel.has(x.file.source_id) ? 'checked' : ''}>` : '';
      o += `<details class="file" data-src="${id}" ${open.has(x.file.source_id) ? 'open' : ''}><summary>${box}<span class="chev" aria-hidden="true"></span><span class="ft"><span class="tt">${esc(x.file.title)}</span>
        <span class="small mut">${why} ${jobTag(x, fixes, an)}</span></span><span class="fr"><span class="v ${vv[0]}">${vv[1]}</span><span class="mut small">${gb(x.file.size)}</span></span></summary>
        <div class="fd"><div class="path">${esc(x.file.path)}</div>${wellHTML(x)}`;
      for (const f of x.findings) {
        const rr = remedyOf(x, f);
        o += `<div class="f"><b>${esc(said(f))}</b> ${rr ? `<span class="tag ${rr[0]}" title="${esc(rr[2])}">${rr[1]}</span>` : ''}<div class="mut small">${esc(plain(f.explain))}</div>${subtitlePickHTML(x, f)}</div>`;
      }
      o += sourceHTML(x) + adviceHTML(x);
      o += lossyOffer(x, fx, an[x.file.source_id]);
      o += copyActions(fx);
      o += `</div></details>`;
    }
    if (pages > 1) o += `<div class="row small" style="justify-content:space-between;margin-top:10px"><button class="ghost small keep" data-page="${L.p - 1}" ${L.p ? '' : 'disabled title="This is the first page"'}>Previous</button>
      <span class="mut">Page ${L.p + 1} of ${pages} · files ${L.p * LIBPAGE + 1}–${L.p * LIBPAGE + shown.length} of ${rows.length}</span>
      <button class="ghost small keep" data-page="${L.p + 1}" ${L.p + 1 < pages ? '' : 'disabled title="This is the last page"'}>Next</button></div>`;
    $('#flist').innerHTML = o;
    document.querySelectorAll('#flist button[data-page]').forEach(b => b.onclick = () => { L.p = +b.dataset.page; again(false); $('#flist').scrollIntoView(); });
    wireUndo((S.fixes || {}).fixes || [], list);
    wireProblem(list);
    wireOriginals(list);
    batch();
  };
  // A filter changed (first: back to page 1): the address remembers it, the tiles and the list redraw.
  const again = first => { if (first) L.p = 0; history.replaceState(history.state, '', libHash(L)); tiles(); list(); };
  // The batch bar over the list while files are picked, and the answer to its last press.
  const batch = () => {
    const el = $('#batch'), n = L.sel.size; if (!el) return;
    if (!n && !L.msg) { el.innerHTML = ''; return; }
    const d0 = libDevice(), fxOn = !!(S.health && S.health.fixes && S.health.fixes.on), anOn = !!(S.analyses && S.analyses.worker && S.analyses.worker.on);
    const anOff = !anOn ? 'File analysis is off on this server.' : '';
    const plOff = !fxOn ? 'Fixes are off on this server, so it keeps no plans.' : !d0 ? NODEVICE : '';
    let b = '';
    if (n) b += `<div class="row"><b>${plural(n, 'file')} picked</b><button id="bAn" class="ghost" ${anOff ? `disabled title="${esc(anOff)}"` : ''}>Analyse</button>
      <button id="bPlan" ${plOff ? `disabled title="${esc(plOff)}"` : ''}>Make a plan for these ${n}</button><button id="bClr" class="link">Clear</button></div>
      ${anOff || plOff ? `<div class="mut small">${esc([anOff, plOff].filter(Boolean).join(' '))}${plOff === NODEVICE ? ' <a href="#/devices">Devices →</a>' : ''}</div>` : ''}
      <div class="mut small">One film of each kind is tried first. Nothing lossy runs without your yes. ${origNever()}</div>`;
    if (L.msg) b += `<div class="${L.msg[0]}" role="status">${L.msg[1]}</div>`;
    el.innerHTML = `<div class="card banner">${b}</div>`;
    const ids = () => [...L.sel];
    const say = (cls, html) => { L.msg = [cls, html]; batch(); };
    const an = $('#bAn'), pl = $('#bPlan'), clr = $('#bClr');
    if (clr) clr.onclick = () => { L.sel.clear(); L.msg = null; list(); };
    if (an) an.onclick = async () => {
      an.disabled = true;
      try {
        const q = await api('/analyses', {method: 'POST', json: {report_id: rep.id, source_ids: ids()}});
        let t = anCounts(q, 'Analysis: queued');
        if (q.refused.length) t += '<ul class="plain">' + q.refused.map(x => '<li>' + esc(x.title || x.source_id) + ': ' + esc(x.reason) + '</li>').join('') + '</ul>';
        say('small', t); await loadJobs(); analysisPanel(rep);
      } catch (e) { say('bad small', esc(e.message)); }
    };
    if (pl) pl.onclick = async () => {
      pl.disabled = true;
      try {
        const p = await proposePlan(d0, ids());
        L.sel.clear(); L.msg = null; openPlan(p); // the plan says what it left out, and why
      } catch (e) { say('bad small', esc(e.message) + (e.code === 'consent_required' ? ' <a href="#/settings?a=s-fixing">Settings → Schedule & storage</a>' : '')); }
    };
  };
  $('#fq').oninput = () => { L.q = $('#fq').value; again(true); };
  $('#fv').onchange = () => { L.v = $('#fv').value; again(true); };
  $('#fr').onchange = () => { L.r = $('#fr').value; again(true); };
  if ($('#fh')) $('#fh').onchange = () => { L.h = $('#fh').value; again(true); };
  $('#flist').onclick = e => lossyClick(e, list);
  $('#flist').onchange = e => {
    if (e.target.dataset.sub) { pickSubtitle(e.target, rep, () => { list(); analysisPanel(rep); fixPanel(rep); }); return; }
    const t = e.target, boxes = () => [...$('#flist').querySelectorAll('input[data-sel]')];
    if (t.id === 'selpage') for (const x of boxes()) { x.checked = t.checked; L.sel[t.checked ? 'add' : 'delete'](x.dataset.sel); }
    else if (t.dataset.sel) { L.sel[t.checked ? 'add' : 'delete'](t.dataset.sel); const all = $('#selpage'); if (all) all.checked = boxes().every(x => x.checked); }
    else return;
    L.msg = null; batch();
  };
  $('#go').onclick = async () => { const b = $('#go'); b.disabled = true; b.textContent = 'Checking…'; try { await checkDevice(d); } catch (e) { alertCard(e); } route(); };
  tiles(); list();
  const panels = async () => { analysisPanel(rep); fixPanel(rep); };
  panels(); pollEvery(gen, async () => { await loadJobs(); if (gen === routeGen) panels(); }, 10000);
}
// The one route the page fixes by: a test-first plan for films on one device (POST /plans), which
// then opens. POST /fixes, the direct queue, stays for the command line and agents.
const NODEVICE = 'Choose the device first: a plan is for one device.';
// The tests run tonight, inside the fix hours, as the direct queue did. (The Report page's choice is the
// place that offers a test now; a plan made here keeps tonight.)
const proposePlan = (d, ids) => api('/plans', {method: 'POST', json: {device: d.id, source_ids: ids, mode: 'test_first', test_when: 'tonight'}});
const openPlan = p => { location.hash = '#/plans/' + encodeURIComponent(p.id); };
// Beside a finding that does not know which subtitle track is turned on: the film's own ASS/SSA tracks to
// pick from (the labels are the server's). The pick is the owner's; others read which track is picked.
function subtitlePickHTML(x, f) {
  const cs = f.subtitle_choices || []; if (!cs.length) return '';
  const now = f.subtitle_track ? f.subtitle_track.index : null, cur = cs.find(c => c.index === now);
  if (S.me.role !== 'owner') return `<div class="small" style="margin-top:8px">${cur ? 'Picked subtitle track: ' + esc(cur.label) : 'The owner can pick the subtitle track turned on in this film.'}</div>`;
  return `<div class="small" style="margin-top:8px"><label class="inl">Subtitle track you turn on <select data-sub="${esc(x.file.source_id)}">
    <option value="">${cur ? 'Not known (clear the pick)' : 'Not known: pick one'}</option>${cs.map(c => `<option value="${c.index}" ${c.index === now ? 'selected' : ''}>${esc(c.label)}</option>`).join('')}</select></label>
    <span role="status" data-submsg></span></div>`;
}
// Keeps or clears the pick, then reads the report again: the server settles it with the pick at once.
async function pickSubtitle(sel, rep, redraw) {
  const gen = routeGen, src = sel.dataset.sub, path = '/settings/subtitle-tracks/' + encodeURIComponent(src), msg = sel.closest('.f').querySelector('[data-submsg]');
  sel.disabled = true; msg.className = 'mut small'; msg.textContent = 'Saving…';
  try {
    if (sel.value === '') await api(path, {method: 'DELETE'});
    else await api(path, {method: 'PUT', json: {index: Number(sel.value), report_id: rep.id}});
    S.report = Object.assign(rep, await reloadReport(rep.id));
  } catch (e) {
    for (const o of sel.options) o.selected = o.defaultSelected;
    sel.disabled = false; msg.className = 'bad small'; msg.textContent = e.message; return;
  }
  if (gen !== routeGen) return; // another page is open by now
  redraw();
  const again = [...document.querySelectorAll('#flist select[data-sub]')].find(s => s.dataset.sub === src); if (again) again.focus();
}
// A file whose only fix loses picture data: offered per file, never from a report-wide button
// (spec §3.3). It goes into a plan like any fix; the loss waits there for its own yes.
function lossyOffer(x, fx, a) {
  const on = S.fixes && S.fixes.worker && S.fixes.worker.on;
  if (!on || fx || !a || a.state !== 'done') return '';
  // An SRT file beside the film, once its subtitle analysis found an eligible track: lossy too (the styling goes).
  const srt = a.kind === 'subtitle' && !a.subtitle_refusal && subtitleFinding(x) && aboutTrack(x, a);
  if (!srt && a.loss !== 'lossy') return '';
  const id = esc(x.file.source_id), d = libDevice();
  return `<div class="f lossy" data-src="${id}"><b>${srt ? 'SRT subtitles beside the film, only with your approval' : 'Lossy copy, only with your approval'}</b>
    <div class="mut small">${srt ? 'An SRT file made from the styled subtitle track is written beside the film, so this device shows the subtitles without converting the video. It keeps the text and timing of every line; the styling (positions, fonts, colours, karaoke) is lost. The film itself is not touched; the loss waits on the plan for your yes.'
      : `The copy keeps the HDR10 picture exactly and converts the Dolby Vision metadata, but drops the full enhancement layer: ${esc(plain(a.reason || 'picture data that profile 8.1 cannot keep'))}. Most TVs show only the base picture anyway. What happens to the original is shown before the plan is made; the loss waits on the plan for your yes.`}</div>
    ${d ? '<div class="row" style="margin-top:8px"><button class="ghost" data-lossy="ask">Make a plan for this film…</button></div>'
    : `<div class="mut small" style="margin-top:8px">${NODEVICE} <a href="#/devices">Devices →</a></div>`}</div>`;
}
async function lossyClick(e, list) {
  const b = e.target.closest('button[data-lossy]'); if (!b) return;
  const box = b.closest('.lossy'), src = box.dataset.src;
  if (b.dataset.lossy === 'ask') {
    const row = b.parentElement;
    row.insertAdjacentHTML('beforebegin', '<div class="mut small" data-preview>Checking the name the copy would get…</div>');
    row.innerHTML = `<button data-lossy="yes" disabled>Make the plan</button><button class="ghost" data-lossy="no">Cancel</button><span class="mut small" data-lossy-msg></span>`;
    const pv = box.querySelector('[data-preview]');
    try { pv.innerHTML = previewHTML(await api('/fixes/preview?source_id=' + encodeURIComponent(src))); }
    catch (err) { pv.className = 'bad small'; pv.textContent = 'The copy\'s name could not be checked: ' + err.message; }
    // The plan only once the copy's name and forecast (or why they are missing) are on screen.
    row.querySelector('[data-lossy="yes"]').disabled = false;
    return;
  }
  if (b.dataset.lossy === 'no') { list(); return; }
  const d = libDevice(), msg = box.querySelector('[data-lossy-msg]');
  if (!d) { msg.className = 'bad small'; msg.innerHTML = ' ' + NODEVICE + ' <a href="#/devices">Devices →</a>'; return; }
  b.disabled = true;
  try { openPlan(await proposePlan(d, [src])); }
  catch (err) { msg.className = 'bad small'; msg.textContent = ' ' + err.message; b.disabled = false; }
}
// A fix's expected time from this server's finished fixes of the same kind (estimate.from history);
// nothing while there are too few of them — the page then keeps its file-size wording.
function aboutTime(e) {
  if (!e || e.from !== 'history' || !(e.seconds > 0)) return '';
  const m = Math.max(1, Math.round(e.seconds / 60));
  return m < 60 ? `about ${m} min` : `about ${Math.floor(m / 60)} h${m % 60 ? ' ' + (m % 60) + ' min' : ''}`;
}
const estimateLine = e => aboutTime(e) ? `<div class="mut small" title="from the fixes of this kind this server finished">${aboutTime(e)}</div>` : '';
// What GET /fixes/preview says before a fix of one file is asked for.
function previewHTML(p) {
  // An SRT subtitle file beside the film: no copy of the film, nothing to group, the film untouched.
  if (p.sidecar) return `<div>Subtitle file: <b>${esc(p.copy_name)}</b> beside the film (the language as the media server lists the track)</div>
    <div>The film itself is not touched; the media server lists the file as a subtitle of the film.</div>`;
  const tile = {together: 'one title with the original, as a second version', separate: 'a title of its own, apart from the original',
    uncertain: 'not certain — the library scan after the copy will tell'}[p.tile] || p.tile;
  const def = {original: 'the original', copy: 'the copy', uncertain: 'not certain'}[p.default_version] || p.default_version;
  // On a library that replaces originals the server says when the original goes (owner decision 2026-12-07, item 3).
  const orig = p.original_note ? `<div>Copy name: <b>${esc(p.copy_name)}</b> (it takes the original's name when published)</div>
    <div class="warn"><b>${esc(p.original_note)}</b></div>`
    : `<div>Copy name: <b>${esc(p.copy_name)}</b> (the original keeps its name)</div><div>The original stays next to the copy, unchanged.</div>`;
  return `${orig}
    <div>In the media server: ${esc(tile)}. <span class="mut">${esc(p.tile_reason)}</span></div>${
    /* When a file name keeps the copy apart: how the files would group (advice only; the service never renames). */
    p.tile_advice ? `<div class="small" data-tile-advice>To show it as one title: ${esc(p.tile_advice)}</div>` : ''}
    <div>Plays by default: ${esc(def)}. <span class="mut">${esc(p.default_reason)}</span></div>${aboutTime(p.estimate)
    ? `<div>The fix takes ${aboutTime(p.estimate)}${p.estimate.peak_bytes > 0 ? ` and uses up to <span class="num">${gb(p.estimate.peak_bytes)}</span> of disk space while it runs` : ''}. <span class="mut">From the fixes of this kind this server finished.</span></div>` : ''}`;
}
function alertCard(e) { $('#view').insertAdjacentHTML('afterbegin', `<div class="card banner bad">${esc(e.message)}</div>`); }

// Files of the report whose fix waits for file analysis: profile 7 files, and
// HDR10+, remux and added-audio-track files while the server runs their fix (the server reads them only then).
const hdr10PlusOn = () => !!S.fixes && !remedyOff(S.fixes.worker, 'hdr10plus_to_hdr10');
const remuxOn = () => !!S.fixes && !remedyOff(S.fixes.worker, 'remux_to_mkv');
const audioOn = () => !!S.fixes && !remedyOff(S.fixes.worker, 'add_eac3_track');
const srtOn = () => !!S.fixes && !remedyOff(S.fixes.worker, 'srt_sidecar');
const waitingFiles = r => r.results.filter(x => x.findings.some(f => f.code === 'dv_profile_7' && f.remedy === 'needs_analysis') ||
  (hdr10PlusFinding(x) && hdr10PlusOn()) || (remuxFinding(x) && remuxOn()) || (audioFinding(x) && audioOn()) || (subtitleFinding(x) && srtOn()));
function analysisPanel(rep) {
  const el = $('#anstate'); if (!el) return;
  const a = S.analyses;
  if (!a) { el.textContent = 'File analysis: the server did not answer.'; return; }
  const files = waitingFiles(rep), n = files.length, wk = a.worker, by = bySource(a.analyses);
  // A profile 7 file still waiting in a report built after its analysis finished was not settled
  // by it (the file changed since, or the analysis could not decide): it may be queued again.
  // An HDR10+ or remux file's finding stays the same after its analysis, so a finished one is done, unless
  // it answered another question (another kind of analysis) or read the file at another size, as the server rules.
  const stale = (x, b, kind) => b.state && ((b.kind || 'dv_profile_7') !== kind || (b.state === 'done' && b.size && x.file.size && b.size !== x.file.size));
  const st = files.map(x => { const b = by[x.file.source_id] || {};
    if (hdr10PlusFinding(x)) return stale(x, b, 'hdr10plus') ? 'again' : b.state;
    if (remuxFinding(x)) return stale(x, b, 'remux') ? 'again' : b.state;
    if (audioFinding(x)) return stale(x, b, 'audio') ? 'again' : b.state;
    if (subtitleFinding(x)) return stale(x, b, 'subtitle') || (b.state && !aboutTrack(x, b)) ? 'again' : b.state;
    return b.state === 'done' && b.finished_at && rep.created_at && Date.parse(b.finished_at) < Date.parse(rep.created_at) ? 'again' : b.state; });
  const finished = st.filter(s => s === 'done' || s === 'failed' || s === 'refused').length, inflight = st.filter(s => s === 'queued' || s === 'running').length;
  const left = st.filter(s => s !== 'done' && s !== 'queued' && s !== 'running').length, busy = (a.counts.queued || 0) + (a.counts.running || 0) > 0;
  let h = '<div class="srow"><b>File analysis</b>';
  if (!n) { el.innerHTML = ''; return; }
  if (!wk.on) h += `<span class="mut">${plural(n, 'file')} could be analysed.</span> ${offLine('File analysis', wk.off_reasons, AOFF, 'h-analysis')}`;
  else {
    if (inflight || finished) {
      let p = finished + ' of ' + n + ' done';
      if (wk.running) p += ' · reading ' + esc(wk.running.title || wk.running.source_id);
      else if (wk.waiting && inflight) p += ' · paused: ' + esc(WAIT[wk.waiting.reason] || wk.waiting.reason);
      else if (inflight) p += ' · starting';
      h += '<span>' + p + '</span>';
    }
    if (!inflight && left) h += `<button id="anGo">Analyse ${plural(left, 'file')}</button>`;
    if (finished && !inflight) h += '<span class="mut small">Check again to see the new labels.</span>';
    if (busy) h += '<button id="anStop" class="ghost">Stop</button>';
  }
  el.innerHTML = h + '</div>';
  wireAnalysisButtons(rep, async () => { await loadJobs(); analysisPanel(rep); });
}
// The answer to "Analyse", counted: a file with nothing analysis can settle (not_analysable) "needs no
// analysis"; only the others were skipped.
function anCounts(q, lead) {
  const none = q.refused.filter(x => x.code === 'not_analysable').length, skip = q.refused.length - none;
  return `${lead} ${q.queued}; already analysed ${q.already_analysed}; already queued ${q.already_queued}` +
    (none ? `; ${none} ${none === 1 ? 'needs' : 'need'} no analysis` : '') + (skip ? `; skipped ${skip}` : '') + '.';
}
function wireAnalysisButtons(rep, again) {
  const go = $('#anGo'), stop = $('#anStop'), msg = $('#anmsg');
  if (go) go.onclick = async () => {
    go.disabled = true; msg.className = 'mut small';
    try {
      const q = await api('/analyses', {method: 'POST', json: {report_id: rep.id}});
      let t = anCounts(q, 'Queued');
      if (q.refused.length) t += '<ul>' + q.refused.map(x => '<li>' + esc(x.title || x.source_id) + ': ' + esc(x.reason) + '</li>').join('') + '</ul>';
      msg.innerHTML = t;
    } catch (e) { msg.className = 'bad small'; msg.textContent = e.message; }
    again();
  };
  if (stop) stop.onclick = async () => {
    stop.disabled = true;
    try { const d = await api('/analyses/queue', {method: 'DELETE'}); msg.className = 'mut small'; msg.textContent = 'Stopped. ' + plural(Number(d.dropped) || 0, 'queued file') + ' removed; finished results are kept.'; }
    catch (e) { msg.className = 'bad small'; msg.textContent = e.message; }
    again();
  };
}

// Files of the report with a lossless fix: profile 7 files settled in the report, or by an
// analysis that finished after it; HDR10+ files whose analysis found HDR10+ metadata to
// remove, while the server runs that fix; remux files whose analysis found every stream can be
// carried into Matroska by copy, while the server runs the remux.
function losslessFiles(rep) {
  const by = bySource((S.analyses || {}).analyses);
  return rep.results.filter(x => { const b = by[x.file.source_id] || {}; return x.findings.some(f => f.code === 'dv_profile_7' &&
    (f.remedy === 'lossless' || (f.remedy === 'needs_analysis' && b.state === 'done' && b.loss === 'lossless'))) ||
    (hdr10PlusFinding(x) && hdr10PlusOn() && b.state === 'done' && b.kind === 'hdr10plus' && b.hdr10plus_messages > 0) ||
    (remuxFinding(x) && remuxOn() && b.state === 'done' && b.kind === 'remux' && !b.remux_refusal); });
}
function fixPanel(rep) {
  const el = $('#fxstate'); if (!el) return;
  const a = S.fixes;
  if (!a) { el.textContent = 'Fixes: the server did not answer.'; return; }
  const files = losslessFiles(rep), wk = a.worker, by = newestFix();
  const st = files.map(x => (by[x.file.source_id] || {}).state);
  const done = st.filter(s => s === 'done').length, inflight = st.filter(s => s === 'queued' || s === 'running').length;
  // Only files with no fix yet, or one that was cancelled (the server queues those again):
  // done, failed, skipped and queued ones are on the Activity screen.
  const freshIDs = files.filter((_, i) => !st[i] || st[i] === 'cancelled').map(x => x.file.source_id), fresh = freshIDs.length;
  const earlier = st.filter(s => s === 'failed' || s === 'refused').length, d = libDevice();
  let h = '<div class="srow"><b>Fixes</b>';
  if (!files.length) h += '<span class="mut">No file here has a lossless fix yet.</span>';
  else if (!wk.on) h += (fresh ? `<span class="mut">${plural(fresh, 'file')} could be fixed without loss.</span> ` : '') + offLine('Fixes', wk.off_reasons, FOFF, 'h-fixes');
  else {
    // The same route as the batch bar: a test-first plan for these films, never a direct queue.
    if (fresh > 0) h += d ? `<button id="fxGo">Make a plan for ${plural(fresh, 'film')} without loss</button>` : `<span class="mut">${NODEVICE} <a href="#/devices">Devices →</a></span>`;
    let p = done + ' of ' + files.length + ' copied';
    if (wk.running) p += ' · copying ' + esc(wk.running.title || wk.running.id);
    else if (wk.waiting && inflight) p += ' · paused: ' + esc(FIXWAIT[wk.waiting.reason] || wk.waiting.reason);
    if (earlier) p += ` · <a href="#/activity">${earlier} failed or skipped</a>`;
    h += '<span>' + p + '</span>';
  }
  if (a.awaiting_confirmation) h += '<a href="#/activity" class="warn"><b>' + a.awaiting_confirmation + ' cop' + (a.awaiting_confirmation > 1 ? 'ies wait' : 'y waits') + ' for your check →</b></a>';
  // A fix that is off here, said only when this report has a file it would help.
  if (wk.on && rep.results.some(hdr10PlusFinding)) h += remediesOffLine((wk.remedies_off || []).filter(o => o.remedy === 'hdr10plus_to_hdr10'));
  if (wk.on && rep.results.some(remuxFinding)) h += remediesOffLine((wk.remedies_off || []).filter(o => o.remedy === 'remux_to_mkv'));
  if (wk.on && rep.results.some(audioFinding)) h += remediesOffLine((wk.remedies_off || []).filter(o => o.remedy === 'add_eac3_track'));
  if (wk.on && rep.results.some(subtitleFinding)) h += remediesOffLine((wk.remedies_off || []).filter(o => o.remedy === 'srt_sidecar'));
  el.innerHTML = h + '</div>';
  // Amber only when the person has something to do.
  const strip = $('#strip'); if (strip) strip.classList.toggle('banner', !!a.awaiting_confirmation);
  const go = $('#fxGo'), msg = $('#fxmsg');
  if (go) go.onclick = async () => {
    go.disabled = true; msg.className = 'mut small';
    try { openPlan(await proposePlan(d, freshIDs)); }
    catch (e) {
      go.disabled = false; msg.className = 'bad small';
      msg.innerHTML = esc(e.message) + (e.code === 'consent_required' || e.code === 'fixes_off' ? ' <a href="#/settings?a=s-fixing">Settings → Schedule & storage</a>' : '');
    }
  };
}

// ---- Activity ---------------------------------------------------------------------
// The state language of an Activity row: [rail class, word]; the class brings the static glyph.
const STATE = {queued: ['wait', 'Waiting'], running: ['run', 'Running'], done: ['done', 'Done'], failed: ['fail', 'Failed'], refused: ['skip', 'Skipped'], undone: ['skip', 'Undone'], cancelled: ['skip', 'Cancelled']};
const counts = c => { const n = [['queued', 'waiting'], ['running', 'running'], ['done', 'done'], ['failed', 'failed'], ['refused', 'skipped'], ['undone', 'undone'], ['cancelled', 'cancelled']].filter(([k]) => c[k]).map(([k, w]) => `${c[k]} ${w}`); return n.length ? `<div class="small mut">${n.join(' · ')}</div>` : ''; };
// One Activity row: rail + glyph + word, the file, how long it took and when it ended, then the details.
// s[1] and file are markup the caller built with esc().
const workRow = (s, file, body, x) => `<div class="st ${s[0]} wrow"><div class="wh"><span class="sw">${s[1]}</span><span class="tt">${file}</span>` +
  `<span class="wm">${esc([mins(x.seconds), when(x.finished_at)].filter(Boolean).join(' · '))}</span></div>${body}</div>`;
// What a queued row waits for, when the worker says it: off, another file in hand, or its pause reason.
const waitsFor = (wk, words, busy) => !wk.on ? 'the worker is off' : wk.running ? busy : wk.waiting ? (words[wk.waiting.reason] || wk.waiting.reason) : '';
const waitLine = w => w ? `<div class="mut small">Waits: ${esc(w)}.</div>` : '';
// How far a running fix's batch is: "x of y" and a 2px determinate bar, when the batch holds more than one fix.
const batchProgress = (x, all) => {
  const b = x.batch ? all.filter(y => y.batch === x.batch) : [];
  if (b.length < 2) return '';
  const past = b.filter(y => y.state !== 'queued' && y.state !== 'running').length;
  return `<div class="mono small mut">${past + 1} of ${b.length} in this batch</div><div class="pbar" aria-hidden="true"><i style="width:${Math.round(past / b.length * 100)}%"></i></div>`;
};
// The element that has the keyboard inside the Activity body, as a selector that finds it again after a redraw.
const focusKey = () => {
  const a = document.activeElement, w = $('#wbody');
  if (!a || !w || !w.contains(a)) return '';
  return a.id ? '#' + CSS.escape(a.id) : [...a.attributes].filter(t => t.name.startsWith('data-')).map(t => `[${t.name}="${CSS.escape(t.value)}"]`).join('');
};
// A folded part of a page: its name, then what it holds. key names it across a redraw (openFolds).
const fold = (key, name, body, open) => `<details class="group" ${key.startsWith('h-') ? 'id' : 'data-fold'}="${esc(key)}" ${open ? 'open' : ''}><summary>${name}</summary><div class="gbody">${body}</div></details>`;
const tuck = (key, body, name = 'Details') => body ? `<details class="more" data-fold="${esc(key)}"><summary>${name}</summary>${body}</details>` : '';
const openFolds = root => new Set([...root.querySelectorAll('details[data-fold][open]')].map(e => e.dataset.fold));
const reopenFolds = (root, was) => root.querySelectorAll('details[data-fold]').forEach(e => { if (was.has(e.dataset.fold)) e.open = true; });
// The 10-second poll redraws the Activity body only when the server's answer changed, so a row
// changes only on a server answer; a button press always redraws. The keyboard stays where it
// was, and the messages under the buttons stay while the screen is open.
let WORKHTML = '';
// Activity (was Work; design product-surface-v1 §2) in four tabs, #/activity?t=<tab>: Queue (what runs
// and what waits, and why; tonight's budget; stop the queue or one plan), Plans (each plan with its kinds
// of fix: test, waiting, confirmed, does not work), History (what ended: checks, observed playback, the
// regression mark, Undo this fix, Delete original; the retention purge is in Settings → Cleanup) and
// Journal (who did what through the API, and every change to a library folder). A link to one fix
// (a=fx-<id>) opens History.
const ENDEDLINK = `<div class="small" style="margin-top:8px"><a href="#/activity?t=history">What already ended →</a></div>`;
const ATABS = [['queue', 'Queue'], ['plans', 'Plans'], ['history', 'History'], ['journal', 'Journal']];
const activityTab = q => ATABS.some(t => t[0] === q.get('t')) ? q.get('t') : (q.get('a') || '').startsWith('fx-') ? 'history' : 'queue';
const ACTIVITY = {
  // Queue lists only what waits or runs; an old #/work link (a finished job's notice) lands here, so the
  // way to what ended is said.
  queue: async () => { const [top, fx] = await fixesHTML('queue'); return top + fx + await analysesHTML('queue') + ENDEDLINK; },
  plans: async () => (await fixesHTML('plans'))[1],
  history: async () => { const [, fx] = await fixesHTML('history'); return fx + originalsHTML() + await analysesHTML('history'); },
  journal: () => journalHTML(),
};
screens.activity = async v => {
  WORKHTML = ''; const gen = routeGen;
  const tab = activityTab(new URLSearchParams(location.hash.split('?')[1] || ''));
  v.innerHTML = `<h1>Activity</h1>
    <nav class="subnav" aria-label="Activity">${ATABS.map(t => `<a href="#/activity?t=${t[0]}"${t[0] === tab ? ' class="on" aria-current="page"' : ''}>${t[1]}</a>`).join('')}</nav><div id="wbody" class="mut card">Loading…</div>`;
  const draw = async poll => {
    let h; try { h = await ACTIVITY[tab](); } catch (e) { if (gen === routeGen) { WORKHTML = ''; $('#wbody').outerHTML = `<div id="wbody">${noServer(e)}</div>`; } return; }
    // Another tab (or screen) opened while this one was loading: its #wbody is not ours.
    if (gen !== routeGen) return;
    if (poll === true && h === WORKHTML) return;
    const k = focusKey(), msgs = ['#anmsg', '#fxmsg', '#plmsg'].map(id => $(id) && [id, $(id).className, $(id).innerHTML]).filter(Boolean);
    const was = openFolds($('#wbody'));
    WORKHTML = h;
    $('#wbody').outerHTML = `<div id="wbody">${h}</div>`;
    reopenFolds($('#wbody'), was);
    // The messages are the page's own escaped text from the last button press.
    for (const [id, cls, html] of msgs) if ($(id) && html) { $(id).className = cls; $(id).innerHTML = html; }
    wireAnalysisButtons({}, draw);
    wireFixes(draw);
    wireUntestedNow($('#wbody'), draw);
    wireOriginals(draw);
    for (const p of PLANS) { const root = document.querySelector(`#wbody [data-plan="${CSS.escape(p.id)}"]`); if (root) wirePlanKinds(root, p, draw); }
    const f = k && $('#wbody ' + k); if (f) f.focus();
  };
  await draw(); pollEvery(gen, () => draw(true), 10000);
};
// File analysis on Activity: Queue has the worker, its stop and the files waiting; History the files it ended.
async function analysesHTML(tab) {
  let a; try { a = await api('/analyses'); } catch (e) { return `<h2>File analysis</h2><div class="card ${e.status === 503 ? 'mut' : 'bad'}">${esc(e.message)}</div>`; }
  const wk = a.worker, c = a.counts || {}, live = x => x.state === 'queued' || x.state === 'running';
  let h = tab === 'queue' ? '<h2>File analysis</h2>' : '';
  // Idle and on: nothing to say.
  if (tab === 'queue' && wk.on && !c.queued && !c.running) return '';
  if (tab === 'queue') {
    let now;
    if (!wk.on) now = offLine('File analysis', wk.off_reasons, AOFF, 'h-analysis');
    else if (wk.running) now = `Reading <b>${esc(wk.running.title || wk.running.source_id)}</b> (read only).`;
    else if (wk.waiting) now = `Paused — ${esc(WAIT[wk.waiting.reason] || wk.waiting.reason)}.`;
    else now = (c.queued ? 'Starting.' : 'Idle — nothing queued.');
    h += `<div class="card"><div>${now}</div>${counts(c)}
      ${wk.on && (c.queued || 0) + (c.running || 0) ? '<div class="row" style="margin-top:10px"><button id="anStop" class="ghost">Stop and empty the queue</button></div>' : ''}<div id="anmsg" class="mut small"></div></div>`;
  }
  const rows = (a.analyses || []).filter(x => live(x) === (tab === 'queue')).sort((x, y) => Date.parse(y.finished_at || y.queued_at || 0) - Date.parse(x.finished_at || x.queued_at || 0));
  if (!rows.length) return h;
  h += `<div class="card wlist">`;
  if (!rows.length) h += '';
  else {
    for (const x of rows) {
      const s = STATE[x.state] || ['', esc(x.state)];
      const l = x.state !== 'done' ? null
        : x.kind === 'remux' ? (x.remux_refusal ? ['warn', 'Cannot be remuxed provably'] : ['ok', 'Can be remuxed to MKV without loss'])
        : x.kind === 'audio' ? (x.audio_refusal ? ['warn', 'A compatible audio track cannot be added provably'] : ['ok', 'A compatible audio track can be added (needs your yes)'])
        : x.kind === 'subtitle' ? (x.subtitle_refusal ? ['warn', 'SRT subtitles cannot be made provably'] : ['ok', 'Styled subtitles an SRT may be made from; checked line by line when made (needs your yes: the styling is lost)'])
        : x.kind !== 'hdr10plus' ? LOSS[x.loss]
        : x.hdr10plus_messages > 0 ? ['ok', 'HDR10+ found: can be fixed without loss'] : ['', 'No HDR10+ found: nothing to remove'];
      h += workRow(s, esc(x.title || x.source_id), (x.size ? `<div class="mut small mono">${gb(x.size)}</div>` : '') + (l ? `<div class="${l[0]}">${l[1]}</div>` : '') +
        (x.state === 'queued' ? waitLine(waitsFor(wk, WAIT, 'the file being read now')) : '') + `<div class="${x.state === 'failed' ? 'bad' : 'mut'} small">${esc(plain(x.reason || x.error || ''))}</div>`, x);
    }
  }
  h += `</div>`;
  return tab === 'history' ? fold('analyses', 'File analysis', h) : h;
}
// Tonight's budget on Queue: what the fixes started tonight against the nightly limit (Settings → Schedule & storage).
function budgetHTML(wk) {
  if (!wk.on) return '';
  const lim = (((S.work || {}).settings) || {}).nightly_rewrite_limit_bytes || 0, used = wk.tonight_bytes || 0;
  return `<div class="small" style="margin-top:8px">Tonight's budget: <span class="mono">${gb(used)}</span>${lim ? ` of <span class="mono">${gb(lim)}</span> used` : ' started'}</div>` +
    (lim ? `<div class="pbar" aria-hidden="true"><i style="width:${Math.min(100, Math.round(used / lim * 100))}%"></i></div>` : '');
}
// The Journal tab: who did what through the API (the audit journal, the owner's to read) and every change
// to a library folder (the placement journal, GET /journal), each linked to its plan, fix or decision.
const JOP = {keep_both: 'Copy published next to its original', replace: "Copy took the original's name", undo_keep_both: 'Copy undone', undo_replace: 'Replace undone', purge: 'Hidden name deleted'};
// The same changes of an SRT file beside a film: there is no copy and no original to speak of.
const JOPSRT = {keep_both: 'Subtitle file published beside its film', undo_keep_both: 'Subtitles removed'};
// An SRT change that did not end done (started, part done, conflict, refused) is named as an attempt:
// a removal that ended in conflict never reads "Subtitles removed".
const JOPSRTTRY = {keep_both: 'Publishing a subtitle file beside its film', undo_keep_both: 'Removing subtitles'};
// The server says which records are of a subtitle file (subtitle_file), so a row is named right even when
// GET /fixes failed.
const jopOf = r => (r.subtitle_file && (r.state === 'done' ? JOPSRT : JOPSRTTRY)[r.op]) || JOP[r.op || 'replace'] || r.op;
// A journal note is written of any published file as "the copy"; of a subtitle file it is told in subtitle words
// (as `playdocarr journal` does): on a library without a no-replace rename the subtitle file's visible name was removed and
// its hidden link stays until the retention purge. Only the words change; the stored note does not.
const SRTNOTE = [[' was unlinked; its data stays under the hidden name ', ' was removed; its hidden link stays as '],
  ["the copy's", "the subtitle file's"], ['the copy', 'the subtitle file'], ['converted file', 'subtitle file']];
const noteOf = r => r.subtitle_file ? SRTNOTE.reduce((n, [a, b]) => n.split(a).join(b), r.note) : r.note;
const JSTATE = {planned: ['warn', 'started'], exchanged: ['', 'part done'], unlinking: ['', 'part done'], done: ['ok', 'done'], conflict: ['bad', 'conflict'], refused: ['bad', 'refused']};
async function journalHTML() {
  const owner = S.me.role === 'owner';
  const [au, jr, fx] = await Promise.allSettled([owner ? api('/audit?limit=100') : null, api('/journal?limit=100'), api('/fixes')]);
  let h = `<h2>Who did what</h2><div class="card"><div class="mut small">Every change asked through the API and every refused request, newest first: the token's name and role, the client it said it was (recorded, never trusted), the plan, fix or decision it named, and the outcome.</div>`;
  if (!owner) h += `<div class="mut small">Reading it needs an owner token; this page uses ${S.me.role ? 'a ' + esc(S.me.role) + ' token' : 'no recognised token'}.</div>`;
  else h += au.status === 'fulfilled' ? auditHTML((au.value || {}).entries || []) : `<div class="bad small">${esc(au.reason.message)}</div>`;
  h += `</div><h2>Library changes</h2><div class="card"><div class="mut small">The placement journal: each change to a library folder is written down before it is made, then as it advances; newest first.</div>`;
  if (jr.status === 'rejected') h += jr.reason.status === 503 ? '<div class="mut small">This server keeps no placement journal (it runs without fixes).</div>' : `<div class="bad small">${esc(jr.reason.message)}</div>`;
  else h += journalRows(jr.value.records || [], fx.status === 'fulfilled' ? fx.value.fixes || [] : []);
  return h + `</div>`;
}
function journalRows(recs, fixes) {
  if (!recs.length) return '<div class="mut small">No library change yet.</div>';
  // A fix's journaled job is <fix id>-<attempt>; an undo or purge names the job it acts on.
  const fixOf = j => j ? fixes.find(x => String(j).startsWith(x.id + '-')) || null : null;
  return `<table class="tbl small"><tr><th>Time</th><th>Change</th><th>Film</th><th>Outcome</th></tr>` + recs.map(r => {
    const s = JSTATE[r.state] || ['', r.state], f = fixOf(r.undoes || r.purges || r.job_id);
    const film = f ? `<a href="#/activity?t=history&a=fx-${esc(f.id)}">${esc(f.title || f.source_id)}</a>` : esc((r.path || '').split('/').pop() || '');
    return `<tr><td data-l="Time" class="nw">${esc(when(r.updated_at))}</td><td data-l="Change">${esc(jopOf(r))}${r.by ? ` <span class="mut">(${esc(r.by)})</span>` : ''}</td>` +
      `<td data-l="Film">${film}<div class="mut">${f ? 'fix ' + esc(f.id) + ' · ' : ''}job ${esc(r.job_id)}</div>${poolPlace(r)}</td><td data-l="Outcome" class="${s[0]}">${esc(s[1])}${r.note ? `<div class="mut">${esc(noteOf(r))}</div>` : ''}</td></tr>`;
  }).join('') + '</table>';
}

// A copy the media server would play worse than its original.
const regressionHTML = (r, can) => r ? `<div class="small warn"><b>Regression:</b> ${esc(r.reason)} <span class="mut">(forecast, ${when(r.checked)}). Nothing was undone by itself${can ? '; you can undo this copy' : ''}.</span></div>` : '';
// Undo of one finished side-by-side fix (POST /fixes/{id}/undo): a button, then a
// confirm row in the page saying what happens, then the result or the refusal.
// UNDO keeps each fix's step across the Activity screen's redraw: {step: ask|busy|done|bad, text, days}.
const UNDO = {};
// The server says whether an undo can run (undoable): false when the copy holds the film's name and no
// original is held to put back, and while fixes are switched off; true when the copy is under its own
// name, even where its original may have moved.
// Said of a fix's original only where no replace touched it.
const origSafe = x => (x.result || {}).replaced || exchangeStopped(x) || origAway(x) ? '' : isSrt(x) ? ' The film was never touched.' : ' The original was never touched.';
// What hiding copies means for the originals, for an answer that may cover films of several libraries.
const origStays = () => replaceOn() ? 'Originals are not deleted; one whose copy took its name gets the name back.' : 'Originals are untouched.';
const undoable = x => x.state === 'done' && x.undoable === true;
// What an undo means for the original, before it and once it ran (done). "Untouched" is said only
// where no replace ever touched the library, and a name is promised back only to an original an undo
// can put back; nothing is said of a fix that is not known here.
function undoOrig(x, done) {
  if (!x) return '';
  if (isSrt(x)) return 'The film is untouched.'; // a file beside the film: it has no original
  const r = x.result || {};
  if (r.replaced && (done || undoable(x))) return done ? 'The original has its name back.' : 'The original gets its name back.';
  if (origAway(x)) return (done ? 'This did not bring the original back. ' : 'This does not bring the original back. ') + origWhere(r);
  if (r.replaced) return '';
  if (exchangeStopped(x)) return done ? 'This did not touch the original.' : 'This does not touch the original.';
  return 'The original is untouched.';
}
// The retention days and the purge consent of the library holding this file (Settings →
// Libraries): {days, auto}; days -1 when unknown (its consent is then not known either); 0 = no wait.
async function retentionDays(x) {
  try {
    const p = await api('/settings/placement'), path = x.local_path || '';
    const lib = (p.libraries || []).filter(l => l.root && (path === l.root || path.startsWith(l.root.replace(/\/$/, '') + '/')))
      .sort((a, b) => b.root.length - a.root.length)[0];
    const st = (lib && lib.settings) || {}, d = st.retention_days;
    return {days: Number.isInteger(d) && d >= 0 ? d : -1, auto: !!lib && lib.undone_copies_purge === true};
  } catch (e) { return {days: -1, auto: false}; }
}
// What becomes of an undone copy: it keeps its space under a hidden name until a retention
// purge deletes it, no sooner than the library's retention days. Without the library's purge
// consent only a run you start does; with it (auto), the automatic purge does by itself.
const purgeWords = (days, auto) => {
  if (!(days >= 0)) return "it stays on disk under a hidden name until a retention purge deletes it, the library's retention days " +
    'after the undo at the earliest: one you start, or the automatic purge on a library you gave that consent';
  if (auto) return 'it stays on disk under a hidden name until this library deletes it by itself (the automatic purge you allowed in Settings) ' +
    'at the first quiet moment ' + (days === 0 ? 'after the undo (this library keeps it no days)' : plural(days, 'day') + ' after the undo');
  return 'it stays on disk under a hidden name until a retention purge you start deletes it, ' +
    (days === 0 ? 'as soon as the undo is done (this library keeps it no days)' : plural(days, 'day') + ' after the undo at the earliest') +
    ' (the automatic purge does not act on this library now, so nothing deletes it on its own)';
};
// An undo's words: a copy's, or an SRT file's beside its film, which is removed, not undone.
const UNDOW = {ask: 'Undo this fix?', what: 'The copy', yes: 'Yes, undo this fix', busy: 'Undoing…', keep: 'Keep the copy', no: 'Not undone',
  button: 'Undo this fix', done: 'Undone: the copy is hidden from the library (gone after the next library scan) and '};
const UNDOSRT = {ask: 'Remove these subtitles?', what: 'The subtitle file', yes: 'Yes, remove these subtitles', busy: 'Removing…', keep: 'Keep the subtitles',
  no: 'Not removed', button: 'Remove these subtitles', done: 'Removed: the subtitle file is hidden from the library (gone after the next library scan) and '};
const undoWords = x => isSrt(x) ? UNDOSRT : UNDOW;
function undoHTML(x) {
  const u = UNDO[x.id] || {}, w = undoWords(x);
  if (u.step === 'done') return `<div class="small ok">${esc(u.text)}</div>`;
  if (!undoable(x)) return '';
  if (u.step === 'ask' || u.step === 'busy') {
    const name = (x.result.sibling || '').split('/').pop();
    return `<div class="card banner small" style="margin-top:6px">${w.ask} ${w.what} <b>${esc(name)}</b> is hidden from the library at once
      (the media server drops it at its next library scan) and ${esc(purgeWords(u.days, u.auto))}. ${esc(undoOrig(x))}
      <div class="row" style="margin-top:6px"><button data-undo-yes="${esc(x.id)}" ${u.step === 'busy' ? 'disabled' : ''}>${u.step === 'busy' ? w.busy : w.yes}</button>
      <button class="ghost" data-undo-no="${esc(x.id)}" ${u.step === 'busy' ? 'disabled' : ''}>${w.keep}</button></div></div>`;
  }
  return (u.step === 'bad' ? `<div class="small bad">${w.no}: ${esc(u.text)}</div>` : '') +
    `<div style="margin-top:6px"><button class="ghost" data-undo="${esc(x.id)}">${w.button}</button></div>`;
}
function wireUndo(rows, again) {
  const fix = id => rows.find(x => x.id === id);
  document.querySelectorAll('button[data-undo]').forEach(b => b.onclick = async () => {
    const x = fix(b.dataset.undo); if (!x) return;
    b.disabled = true;
    UNDO[x.id] = Object.assign({step: 'ask', orig: undoOrig(x, true)}, await retentionDays(x));
    again();
  });
  document.querySelectorAll('button[data-undo-no]').forEach(b => b.onclick = () => { delete UNDO[b.dataset.undoNo]; again(); });
  document.querySelectorAll('button[data-undo-yes]').forEach(b => b.onclick = async () => {
    const id = b.dataset.undoYes, u = UNDO[id] || {}, w = undoWords(fix(id));
    UNDO[id] = Object.assign(u, {step: 'busy'}); b.disabled = true; b.textContent = w.busy;
    try {
      await api('/fixes/' + encodeURIComponent(id) + '/undo', {method: 'POST'});
      UNDO[id] = {step: 'done', text: w.done + purgeWords(u.days, u.auto) + '. ' + (u.orig || '')};
    } catch (e) {
      // A refusal names the file a person may remove by hand; nothing was changed.
      UNDO[id] = {step: 'bad', text: e.message + (e.code === 'busy' ? ' Try again when that fix ends.' : '')};
    }
    again();
  });
}
// What the latest library scan shows of a finished copy: one title or two, and which version plays first.
const SCANTILE = {together: 'One title with the original (two versions)', separate: 'Its own title, apart from the original', not_scanned: 'Not in the latest scan yet — the tile shows after the next library scan and report'};
const SCANDEF = {original: 'plays the original first', copy: 'plays the copy first', unknown: 'which version plays first is not known yet'};
const scanHTML = x => {
  if (!x.tile) return '';
  let h = `<div class="mut small">Tile: ${esc(SCANTILE[x.tile] || x.tile)}${x.default_version ? '; ' + esc(SCANDEF[x.default_version] || x.default_version) : ''}.</div>`;
  if (x.tile_note) h += `<div class="small warn">${esc(x.tile_note)}</div>`;
  return h;
};
// The fixes of one Activity tab. Queue: the copies waiting for a person's check (the canary of each
// batch), the copies whose check failed with the undo they offer, what runs and waits with tonight's
// budget, and the plans in progress. Plans: every plan with its kinds of fix. History: every fix that
// ended, with the checks its copy passed and what can still be done with it.
// Returns [the cards that ask for a check, the rest].
async function fixesHTML(tab) {
  let a; try { a = await api('/fixes'); } catch (e) { return ['', `<h2>Fixes</h2><div class="card bad">${esc(e.message)}</div>`]; }
  const [ds, pl] = await Promise.all([openDecisions(), plansList(tab === 'plans' ? 50 : 10), loadOriginals()]);
  OPEN = ds || []; FIXROWS = a.fixes || []; PLANS = Array.isArray(pl) ? pl : [];
  if (tab === 'plans') return ['', plansHTML(pl, true)];
  const wk = a.worker, c = a.counts || {};
  let now;
  if (!wk.on) now = offLine('Fixes', wk.off_reasons, FOFF, 'h-fixes');
  else if (wk.running) now = `Copying <b>${esc(wk.running.title || wk.running.id)}</b> — the original is only read.`;
  else if (wk.waiting) now = `Paused — ${esc(FIXWAIT[wk.waiting.reason] || wk.waiting.reason)}${wk.waiting.detail ? ' (' + esc(wk.waiting.detail) + ')' : ''}${wk.waiting.next ? '; next opening ' + esc(when(wk.waiting.next)) : ''}.`;
  else now = c.queued ? 'Starting.' : 'Idle — nothing queued.';
  let h = '';
  const canaries = (a.fixes || []).filter(x => x.state === 'done' && x.canary_state === 'waiting');
  // Each waiting test's plan (for its way forward): from the list, or read when the list is too short.
  const cplans = {};
  for (const p of PLANS) cplans[p.id] = p;
  const more = [...new Set(canaries.map(x => x.plan_id).filter(id => id && !cplans[id]))];
  (await Promise.all(more.map(id => api('/plans/' + encodeURIComponent(id)).catch(() => null)))).forEach(p => { if (p) cplans[p.id] = p; });
  for (const x of canaries) {
    const where = (x.result && x.result.sibling) || x.server_path || '', cd = openFor(x.id, 'canary');
    const cp = cplans[x.plan_id], ct = cp && (cp.items || []).find(i => i.fix_id === x.id && i.test);
    const forward = ct ? untestedNowHTML(cp, ct.recipe) : '';
    h += `<div class="st need canary"><span class="sw">Needs you</span><h3>Check ${isSrt(x) ? 'the new subtitles' : 'this copy'} on your device: ${esc(x.title || x.source_id)}</h3><div class="path">${esc(where)}</div>${regressionHTML(x.regression, undoable(x))}${x.regression ? undoHTML(x) : ''}`;
    // The test's question opens when the media server lists the copy; its answers live on its page.
    // Either way the rest of its kind may go without waiting (user-flow-v1 condition 7).
    if (cd) h += `${tuck('cn-' + x.id, `<p class="small">${esc(cd.note)}</p>${cd.seen && cd.seen.words ? `<div class="small">What the server saw: ${esc(cd.seen.words)}</div>` : ''}`, 'How to test it')}
      <div class="row"><a href="${decisionHref(cd.id)}"><b>Answer the test →</b></a></div>${forward}</div>`;
    else if (ds) h += `<p class="small">${esc(listWaitWords(isSrt(x)))} Its question opens then; a notice says so.${origSafe(x)}</p>${forward}</div>`;
    else if (isSrt(x)) h += `<p class="small">After the media server's next library scan, open the film itself on your device and turn on the new external SRT subtitles. If they show and the video is not converted, confirm it, and the rest of its plan runs during your fix hours (Settings → Schedule & storage). If not, stop: only this plan stops, its queued fixes are cancelled, no other plan is touched, and you are offered to undo this fix. The film was never touched.</p>
      <div class="row pair"><button class="outline strong" data-confirm="${esc(x.id)}">The subtitles showed — continue</button><button class="outline strong" data-reject="${esc(x.id)}">Something was wrong — stop and offer undo</button></div></div>`;
    // A server that keeps no decisions: two equal outlined answers, neither filled, so a sleepy tap must not lean toward "continue".
    else h += `<p class="small">After the media server's next library scan, play the new version on your device. If it plays directly (no transcoding), confirm it, and the rest of its plan runs during your fix hours (Settings → Schedule & storage). If not, stop: only this plan stops, its queued fixes are cancelled, no other plan is touched, and you are offered to undo this copy.${origSafe(x)}</p>
      <div class="row pair"><button class="outline strong" data-confirm="${esc(x.id)}">It played directly — continue</button><button class="outline strong" data-reject="${esc(x.id)}">It did not play directly — stop and offer undo</button></div></div>`;
  }
  // A canary that did not play: its plan stopped; the copy stays until it is undone or kept.
  // The card lasts while its regression decision is open (or, on a server that keeps no
  // decisions, while this page remembers the stop).
  const failed = (a.fixes || []).filter(x => x.state === 'done' && x.canary_state === 'failed' && (openFor(x.id, 'regression') || STOPPED[x.id]));
  for (const x of failed) {
    const where = (x.result && x.result.sibling) || x.server_path || '', r = openFor(x.id, 'regression');
    const head = isSrt(x) ? `<h3>The new subtitles were not right: ${esc(x.title || x.source_id)}</h3>` : `<h3>This copy did not play directly: ${esc(x.title || x.source_id)}</h3>`;
    h += `<div class="st need canary"><span class="sw">Needs you</span>${head}<div class="path">${esc(where)}</div>
      <p class="small">Its plan stopped: the fixes still queued in it are cancelled; no other plan was touched.${origSafe(x)}${!undoable(x) ? '' : isSrt(x) ? ' Undo this fix, or keep the subtitles.' : ' Undo this copy, or keep it.'}</p>
      ${undoHTML(x)}${r && (UNDO[x.id] || {}).step !== 'ask' ? `<div style="margin-top:6px"><button class="ghost" data-dismiss="${esc(r.id)}" data-fix="${esc(x.id)}">Keep it; do not ask again</button></div>` : ''}</div>`;
  }
  // The copies waiting for a person's check go first on the screen.
  const top = h; h = '';
  const rows = (a.fixes || []).slice().sort((x, y) => Date.parse(y.finished_at || y.queued_at || 0) - Date.parse(x.finished_at || x.queued_at || 0));
  if (tab === 'history') {
    const ended = rows.filter(x => !LIVEJOB[x.state]);
    h += `<h2>Fixes</h2><div class="card wlist">` + (ended.length ? ended.map(x => fixRow(x, rows, wk)).join('')
      : '<span class="mut">No fix has ended yet.</span>') + `</div>`;
    return ['', h];
  }
  h += `<h2>Fixes</h2><div class="card"><div>${now}</div>${wk.on ? remediesOffLine(wk.remedies_off) : ''}${poolPendingLine(wk)}${counts(c)}${budgetHTML(wk)}
    ${wk.on && (c.queued || 0) + (c.running || 0) ? '<div class="row" style="margin-top:10px"><button id="fxStop" class="ghost">Stop fixes and empty the queue</button></div>' : ''}<div id="fxmsg" class="mut small"></div></div>`;
  const live = rows.filter(x => LIVEJOB[x.state]);
  h += `<div class="card wlist">` + (live.length ? live.map(x => fixRow(x, rows, wk)).join('')
    : `<span class="mut">Nothing waits.</span>`) + `</div>`;
  // The plans in progress, each with its own stop ("Cancel this plan"); every plan is under Plans.
  if (Array.isArray(pl)) { const open = pl.filter(planOpen); h += `<h2>Plans in progress</h2><div class="card wlist">${open.length ? open.map(planRow).join('') : '<span class="mut small">No plan is in progress.</span>'}</div><div id="plmsg" class="mut small"></div>`; }
  else h += plansHTML(pl);
  return [top, h];
}
const LIVEJOB = {queued: 1, running: 1};
let FIXROWS = [], PLANS = [];
// Who settled a test copy, as seen on History: the person, or the server watching playback (a pass
// by "fix the rest untested" says so in its own words).
const CANARYBY = {owner: 'you said it played right', playback: 'the server saw it play directly on your device'};
// One fix on Activity (Queue or History): its state, file, fix and size, then what became of it.
// A line that warns stays in sight; one that only informs goes under Details.
const warns = h => /class="[^"]*\b(warn|bad)\b/.test(h), loud = h => warns(h) ? h : '', hush = h => warns(h) ? '' : h;
function fixRow(x, rows, wk) {
  const waits = x.state === 'done' && x.canary_state === 'waiting', nogo = x.state === 'done' && x.canary_state === 'failed';
  const s = waits ? ['need', 'Needs your check'] : nogo ? ['fail', isSrt(x) ? 'Not right' : 'Did not play'] : x.state === 'undone' && isSrt(x) ? ['skip', 'Removed'] : (STATE[x.state] || ['', esc(x.state)]), checks = ((x.result || {}).report || {}).checks || [];
  let res = esc(plain(x.reason || x.error || ''));
  if (x.state === 'queued') res = waitLine(rows.some(y => y.batch && y.batch === x.batch && y.state === 'done' && y.canary_state === 'waiting')
    ? (isSrt(x) ? 'your check of this batch\'s first subtitles (above)' : 'your check of this batch\'s first copy (above)') : waitsFor(wk, FIXWAIT, 'the file being copied now')) + res;
  else if (x.state === 'running') res = batchProgress(x, rows) + res;
  else if (x.state === 'failed' && res) res = `<div class="bad">${res}</div>`;
  // Observed playback: how a test copy's check was settled.
  const seen = x.canary_state === 'passed' ? `<div class="small ok">Test: ${esc(canaryWord('passed', x.canary_by, {}, isSrt(x)))}${CANARYBY[x.canary_by] ? ' — ' + CANARYBY[x.canary_by] : ''}.</div>` : '';
  const readyWords = isSrt(x) ? 'Subtitles ready; play the film with them on your device' : 'Copy ready; play it on your device';
  // A failed test of subtitles holds only its kind: the row says that test's result, nothing of the plan.
  const nogoWords = isSrt(x) ? 'Subtitles added, but they were not right on your device' : 'Copy added, but it did not play directly on your device; its plan stopped';
  if (x.state === 'done') res = (waits ? readyWords : nogo ? `<span class="warn">${nogoWords}</span>` : doneWords(x)) + stoppedHTML(x) + regressionHTML(x.regression, undoable(x)) + laterHTML(x) + loud(scanHTML(x)) + loud(arrRescanHTML(x)) +
    tuck('fx-' + x.id, (checks.length ? `<div class="mut small">${checks.filter(k => k.ok).length} of ${checks.length} checks passed</div>` : '') + seen + hush(scanHTML(x)) + hush(arrRescanHTML(x)) + stagesHTML(x)) + undoHTML(x) + origHTML(x) + origClosed(x) + problemHTML(x);
  else if (x.state === 'undone') res = ((UNDO[x.id] || {}).step === 'done' ? undoHTML(x)
    : `${isSrt(x) ? 'Subtitles removed' : 'Copy undone'} ${esc(when(x.undone_at))}: hidden from the library. ${esc(undoOrig(x, true))}` +
      (x.purge_at ? `<div class="mut small">A retention purge you start may delete it from ${esc(when(x.purge_at))}.</div>` : '')) +
    poolPendingHTML(x) +
    // The undo's own rescan; one from before the undo is about a copy no longer in view.
    ((x.arr_rescan || {}).event === 'undo' ? arrRescanHTML(x) : '');
  res += leftPartialsHTML(x);
  const fn = FIXNAME[x.remedy] || [x.remedy || '', ''];
  return workRow(s, `<span id="fx-${esc(x.id)}"></span>` + esc(x.title || x.source_id), `<div class="mut small">${fn[0] ? `<span title="${esc(fn[1])}">${esc(fn[0])}</span>` : ''}${fn[0] && x.size ? ' · ' : ''}${x.size ? `<span class="mono">${gb(x.size)}</span>` : ''}</div>${x.state === 'done' ? '' : stagesHTML(x)}<div>${res}</div>`, x);
}
// Unfinished partials of attempts that could not be removed when the attempt ended or at a start
// (left_partials): each stays on disk, named with why, for a person.
const leftPartialsHTML = x => (x.left_partials || []).map(l =>
  `<div class="small warn">An attempt's unfinished file was left on disk: ${esc(l.path)} — ${esc(l.reason)}</div>`).join('');
// The latest ended attempt's stages in the order they ran ("convert 10 min · mux 31 min · verify 12 min")
// and the most space it used; nothing for a fix measured before stages were kept.
const stageSecs = s => s >= 60 ? mins(s) : Math.round(s || 0) + ' s';
function stagesHTML(x) {
  const st = (x.stages || []).map(g => `${String(g.name || '').replace('_', ' ')} ${stageSecs(g.seconds)}`).join(' · ');
  const peak = [x.peak_scratch_bytes ? `${gb(x.peak_scratch_bytes)} on scratch` : '', x.peak_library_bytes ? `${gb(x.peak_library_bytes)} beside the original` : ''].filter(Boolean).join(', ');
  if (!st && !peak) return '';
  return `<div class="mut small">${esc(st)}${st && peak ? ' · ' : ''}${peak ? `used at most ${esc(peak)}` : ''}</div>`;
}
// On a copy kept next to its original while the replace gate is shut: "Delete original" is not offered, and says so.
const origClosed = x => x.state === 'done' && x.result && x.result.sibling && !x.result.replaced && S.me.role === 'owner' && ORIGS && ORIGS.closed
  ? '<div class="mut small" style="margin-top:6px">Delete original: not offered in this version.</div>' : '';
// "Something was wrong" on a published copy (POST /fixes/{id}/problem), the owner's word only: a
// symptom, then that kind holds on the plan's device and a card says what may help. A copy still
// waiting for its test answer is answered on its test instead. PROB keeps each fix's step across
// the Activity screen's redraw: {step: ask|done, text, link}.
const PROB = {};
const problemable = x => S.me.role === 'owner' && x.state === 'done' && !!(x.result && x.result.sibling) && x.canary_state !== 'waiting' && x.canary_state !== 'failed';
// The device the kind then holds on: a plan's copy, its plan's. A copy no plan made (the direct
// queue of the command line, or an older page) needs one the server knows, as the server rules
// (directCopyDevice): its report's device while kept, else the only device. Otherwise, why not.
const problemDevice = x => !!x.plan_id || !!(x.device_id && S.devices.some(d => d.id === x.device_id)) || S.devices.length === 1;
const problemWhy = () => 'This copy was not made by a plan, and ' + (S.devices.length ? 'the server keeps more than one device and cannot tell which one it was for.' : 'the server keeps no device. Name your device under Devices first.');
function problemHTML(x) {
  const st = PROB[x.id] || {};
  if (st.step === 'done') return `<div class="small ok">${esc(st.text)} <a href="${st.link}">What may help →</a></div>`;
  if (!problemable(x)) return '';
  if (!problemDevice(x)) return `<div class="mut small" style="margin-top:6px">"Something was wrong" is not offered here. ${esc(problemWhy())}</div>`;
  if (st.step === 'ask') return `<div class="row small" data-prob="${esc(x.id)}" style="margin-top:6px">${symptomSelect(isSrt(x))}<button class="small" data-prob-send>Report it</button><button class="small ghost" data-prob-no>Not now</button>
    <span class="${st.text ? 'bad' : 'mut'}">${st.text ? esc(st.text) : 'The films of this kind then wait on this device; other kinds go on.'}</span></div>`;
  return `<div style="margin-top:4px"><button class="small ghost" data-prob-ask="${esc(x.id)}">Something was wrong</button></div>`;
}
function wireProblem(again) {
  document.querySelectorAll('button[data-prob-ask]').forEach(b => b.onclick = () => { PROB[b.dataset.probAsk] = {step: 'ask'}; again(); });
  document.querySelectorAll('[data-prob]').forEach(row => {
    const id = row.dataset.prob;
    row.querySelector('[data-prob-no]').onclick = () => { delete PROB[id]; again(); };
    row.querySelector('[data-prob-send]').onclick = async e => {
      e.target.disabled = true;
      try {
        const d = await api('/fixes/' + encodeURIComponent(id) + '/problem', {method: 'POST', json: {symptom: row.querySelector('[data-x=symptom]').value}});
        PROB[id] = {step: 'done', text: 'Noted: the films of this kind wait on this device; other kinds go on.', link: decisionHref(d.id)};
      } catch (err) { PROB[id] = {step: 'ask', text: err.message}; }
      again();
    };
  });
}
// The open decisions the Activity screen read last, and the canaries this page stopped.
let OPEN = [];
const STOPPED = {};
const openFor = (fixID, kind) => OPEN.find(d => d.kind === kind && d.fix_id === fixID && d.state === 'open') || null;
// A canary answer resolves the canary decision about it (POST /decisions/{id}/resolve), so the
// fix, its plan and the decision move together. On a server that keeps no decisions, or for a
// canary with none, the fix's own route does the same on the server.
async function answerCanary(fixID, resolution) {
  const d = ((await openDecisions()) || []).find(x => x.kind === 'canary' && x.fix_id === fixID);
  if (d) return resolveDecision(d.id, resolution, '');
  return api('/fixes/' + encodeURIComponent(fixID) + (resolution === 'continue' ? '/confirm' : '/reject'), {method: 'POST'});
}
function wireFixes(again) {
  wireUndo(FIXROWS, again);
  wireProblem(again);
  const stop = $('#fxStop'), msg = $('#fxmsg');
  const say = (cls, text) => { msg.className = cls; msg.textContent = text; };
  // The global Stop keeps its meaning: every queued fix of every plan, and the file being fixed.
  if (stop) stop.onclick = async () => {
    stop.disabled = true;
    try { const d = await api('/fixes/queue', {method: 'DELETE'}); say('mut small', 'Stopped. ' + plural(Number(d.dropped) || 0, 'fix', 'fixes') + ' ended: the queued ones are cancelled and stay in the list; a partial copy was discarded; originals are untouched.'); }
    catch (e) { say('bad small', e.message); }
    again();
  };
  // The canary stop: only that canary's plan stops, and its copy is offered for undo.
  document.querySelectorAll('button[data-reject]').forEach(b => b.onclick = async () => {
    b.disabled = true;
    try {
      await answerCanary(b.dataset.reject, 'stop'); STOPPED[b.dataset.reject] = true;
      say('mut small', 'Stopped this plan only: its queued fixes are cancelled; no other plan was touched. Undo the copy (top of this screen), or keep it.');
    } catch (e) { say('bad small', e.message); }
    again();
  });
  document.querySelectorAll('button[data-confirm]').forEach(b => b.onclick = async () => {
    b.disabled = true;
    try { await answerCanary(b.dataset.confirm, 'continue'); msg.className = 'mut small'; msg.textContent = ''; }
    catch (e) { msg.className = 'bad small'; msg.textContent = e.message; }
    again();
  });
  document.querySelectorAll('button[data-dismiss]').forEach(b => b.onclick = async () => {
    b.disabled = true;
    try { await resolveDecision(b.dataset.dismiss, 'dismiss', ''); delete STOPPED[b.dataset.fix]; say('mut small', 'Kept: the copy stays, and nothing asks about it again. You can still undo it from its row.'); }
    catch (e) { say('bad small', e.message); }
    again();
  });
  document.querySelectorAll('button[data-plan-cancel]').forEach(b => b.onclick = async () => {
    b.disabled = true; const pm = $('#plmsg');
    try { await api('/plans/' + encodeURIComponent(b.dataset.planCancel) + '/cancel', {method: 'POST'}); pm.className = 'mut small'; pm.textContent = 'Plan cancelled: its queued fixes are cancelled and stay in the list; a fix already running finishes. Originals are untouched.'; }
    catch (e) { pm.className = 'bad small'; pm.textContent = e.message; }
    again();
  });
}

// ---- Plans and decisions ------------------------------------------------------------
// A plan is a saved batch of proposed fixes for one device (GET /plans); a decision is one
// thing only the owner answers (GET /decisions). A server without fixes keeps neither and
// answers 503 plans_unavailable; the page then shows nothing of them.
const PLANSTATE = {proposed: ['need', 'Waits for a decision'], approved: ['wait', 'Approved'], running: ['run', 'Running'], done: ['done', 'Done'],
  cancelled: ['skip', 'Cancelled'], rejected: ['skip', 'Rejected'], expired: ['skip', 'Expired']};
const ITEMSTATE = {pending: 'Waits for approval', held: 'Waits for the test of its kind', approved: 'Approved', rejected: 'Rejected', stale: 'File changed — analyse it again and propose a new plan', expired: 'Approval lapsed', queued: 'Queued'};
const CANARYWORD = {waiting: 'First copy waits for your check', passed: 'First copy played directly', failed: 'First copy did not play directly; the plan stopped'};
// An SRT file beside a film is no copy and no version of it: the words of its test speak of subtitles.
// isSrt: a fix (or a plan's item) of that kind; srtAsk: a decision about one; srtCanary: a plan's test.
const isSrt = x => !!x && x.remedy === 'srt_sidecar';
const srtAsk = d => !!(d.seen && d.seen.sidecar) || d.recipe === 'srt_sidecar';
const srtCanary = p => isSrt((p.items || []).find(i => i.fix_id && i.fix_id === p.canary.fix_id));
const SRTWORD = {waiting: 'The first new subtitles wait for your check', passed: 'The first new subtitles showed on your device', failed: 'The first new subtitles were not right; the plan stopped'};
// How a first copy's check stands, in words (srt: the check of subtitles beside the film). A pass by "fix the
// rest untested" confirmed nothing, and a failed test of a kind holds only that kind: the plan's other kinds go on.
function canaryWord(state, by, p, srt) {
  if (state === 'passed' && by === 'untested') return 'Rest fixed without a test (nothing confirmed)';
  if (state === 'failed' && (p.mode === 'test_first' || p.mode === 'untested')) {
    if (srt) return 'Something was wrong with the new subtitles; this kind waits';
    return 'Something was wrong with the test copy; this kind waits';
  }
  return (srt ? SRTWORD : CANARYWORD)[state] || state;
}
const DKIND = {plan: 'Approve a plan of fixes', lossy: 'Approve lossy fixes', when_now: 'Let a plan run now, outside your fix hours',
  canary: 'Your test copy is ready', regression: 'A copy plays worse than its original.', error: 'A fix failed',
  release: 'Fix the rest of a kind', wrong: 'Something was wrong with a copy', purge_conflict: 'The automatic purge stopped at a file it did not expect'};
const SRTKIND = {canary: 'Your new subtitles are ready to test', wrong: 'Something was wrong with the new subtitles',
  regression: 'The new subtitles were not right.'};
const dkind = d => (srtAsk(d) && SRTKIND[d.kind]) || DKIND[d.kind] || d.kind;
// The question each Home card asks, in the words of the user-flow design; one primary answer follows.
const CARDQ = {plan: 'A plan of fixes waits for your approval.',
  lossy: 'These copies lose some picture data, so each needs your yes.',
  when_now: 'A plan asks to run now, outside your fix hours, while nothing plays.',
  canary: 'Watch it on your TV — two minutes and one jump ahead is enough. Did it play right?',
  regression: 'A copy plays worse than its original.', // then undoQ
  error: 'A fix failed. The original is untouched.',
  release: 'The test played right. Fix the remaining films of this kind:',
  wrong: 'What may help, cheapest first. Nothing is hidden or deleted on its own.',
  purge_conflict: 'The automatic purge met a file it did not expect and stopped; nothing was deleted past it.'};
// A fix that failed once putting its copy in the library had begun: nothing is promised about the original.
const PLACEQ = 'A fix failed after it had begun to put its copy in the library. The reason, and where the files are, is on the Activity screen, under History.';
// Whether the copy of a regression card (fx, its fix once loaded) can be undone, and what that means for the original.
// An SRT file beside its film (srt: by its decision or its fix) is removed, not undone, and has no original.
const undoQ = (fx, srt = isSrt(fx)) => !fx ? '' : srt ? (undoable(fx) ? ' Remove them? ' + undoOrig(fx) : ' They cannot be removed now.')
  : undoable(fx) ? ' Undo it? ' + undoOrig(fx) : ' It cannot be undone now.';
const SRTREGQ = 'The film was not right on your device with its new subtitles.';
const cardQ = (d, fx) => d.kind === 'error' && d.placement_begun ? PLACEQ : d.kind === 'regression' ? (srtOf(d, fx) ? SRTREGQ : CARDQ.regression) + undoQ(fx, srtOf(d, fx)) : CARDQ[d.kind] + (d.kind === 'plan' ? ' ' + origNever() : '');
// Each answer in words, by kind/resolution. continue and stop are a test's answers of an older build.
const DRES = {'plan/approve': 'Approve the plan', 'plan/lossless_only': 'Approve the fixes that lose nothing', 'plan/reject': 'Reject the plan',
  'lossy/approve': 'Approve the lossy fixes', 'lossy/reject': 'Reject the lossy fixes', 'when_now/approve': 'Run it now', 'when_now/reject': 'Wait for my fix hours',
  'canary/continue': 'It played directly — continue', 'canary/stop': 'It did not play directly — stop and offer undo',
  'canary/played_right': 'It played right', 'canary/something_wrong': 'Something was wrong', 'canary/didnt_watch': "I didn't watch it yet",
  'canary/release_untested': 'Fix the remaining films anyway, untested',
  'release/tonight': 'Fix them tonight', 'release/now_when_idle': 'Fix them now, when the server is idle', 'release/later': 'Later',
  'wrong/test_another': 'Test another film of this kind', 'wrong/dont_offer': "Don't offer this fix for this device",
  'wrong/hide_copy': 'Hide this copy', 'wrong/hide_kind': 'Hide every copy of this kind on this device', 'wrong/dismiss': 'Leave the waiting films unfixed',
  'regression/undo': 'Undo this fix', 'regression/dismiss': 'Keep the copy', 'error/retry': 'Try again', 'error/dismiss': 'Dismiss',
  'purge_conflict/dismiss': 'I looked at it — let the automatic purge go on'};
// What a person says was wrong with a copy (the API's symptoms), in words.
const FIXSYM = {no_picture: 'No picture', wrong_colours: 'Wrong colours', no_sound: 'No sound', sound_out_of_step: 'Sound out of step with the picture',
  stutter: 'Stutters or judders', wont_start: "Wouldn't start", cant_find_copy: "Couldn't find the copy", server_converted: 'The server still converted it'};
const SRTSYM = {cant_find_copy: 'The subtitles did not show'}; // an SRT file beside the film: no copy to find
const symptomSelect = srt => `<select data-x="symptom" aria-label="What was wrong">${Object.keys(FIXSYM).map(k => `<option value="${k}">${(srt && SRTSYM[k]) || FIXSYM[k]}</option>`).join('')}</select>`;
// The answers of an SRT file's wrong card, where a copy's speak of hiding a copy; the resolutions are the same.
// A regression card's subtitles are known by its fix (fx), once loaded.
const SRTRES = {'wrong/hide_copy': 'Remove these subtitles', 'wrong/hide_kind': 'Remove the subtitles of every film of this kind',
  'regression/undo': 'Remove these subtitles', 'regression/dismiss': 'Keep the subtitles'};
const srtOf = (d, fx) => srtAsk(d) || isSrt(fx);
const resWord = (d, r, fx) => (srtOf(d, fx) && SRTRES[d.kind + '/' + r]) || DRES[d.kind + '/' + r] || (r === 'closed' ? 'closed by the service' : r);
// What happened, after an answer went through.
const DDONE = {'plan/approve': 'Approved: the fixes are queued and run during your fix hours while nothing plays; the first copy waits for your check.',
  'plan/lossless_only': 'The fixes that lose nothing are approved and queued; the lossy ones still wait for your decision.', 'plan/reject': 'Rejected: nothing of this plan runs.',
  'lossy/approve': 'The lossy fixes are approved and queued.', 'lossy/reject': 'The lossy fixes are rejected; the rest of the plan is unchanged.',
  'when_now/approve': 'It may start now, outside your fix hours, as soon as nothing plays.', 'when_now/reject': 'It waits for your fix hours.',
  'canary/continue': 'Confirmed: the rest of this plan runs at the next opening, while nothing plays.',
  'canary/stop': 'Stopped this plan only: its queued fixes are cancelled; no other plan was touched.',
  'regression/undo': 'Undone: the copy is hidden from the library (gone after the next library scan).', // then the original (doneWord)
  'regression/dismiss': 'Kept: the copy stays, and nothing asks about it again.', 'error/retry': 'Queued again in its plan.', 'error/dismiss': 'Dismissed.',
  'canary/played_right': 'Confirmed: your device remembers that this kind of fix plays right there. A new card asks when to fix the rest of the kind.',
  'canary/something_wrong': 'Noted: the films of this kind wait on this device; other kinds go on. A new card says what may help.',
  'canary/didnt_watch': 'The test keeps waiting; there is no deadline. One reminder comes on the day you picked.',
  'canary/release_untested': 'Released: the rest of this kind is fixed without a test. Your device remembers the kind as not tested, so a later plan offers a test again.',
  'release/tonight': 'Approved: the rest of this kind runs tonight in your fix hours, while nothing plays.',
  'release/now_when_idle': 'Approved: the rest of this kind starts as soon as the server is idle.', 'release/later': 'Nothing changed; this card stays.',
  'wrong/test_another': 'Another film of this kind is its test now; it is fixed first and you are asked again.',
  'wrong/dont_offer': 'This fix is no longer offered for this device; its waiting films are refused. Devices → clear it to offer it again.',
  'wrong/hide_copy': 'Hidden: the copy leaves the library (the media server drops it at its next scan). The original stays in the library.',
  'wrong/hide_kind': 'Hidden: every copy of this kind for this device leaves the library. The originals stay in it.',
  'wrong/dismiss': 'Closed: the waiting films of this kind are not fixed.',
  'purge_conflict/dismiss': 'The automatic purge may run again. The file it stopped at stays; the service never deletes that name.'};
const SRTDONE = {'wrong/hide_copy': 'Removed: the subtitle file leaves the library (the media server drops it at its next scan). The film is untouched.',
  'wrong/hide_kind': 'Removed: the subtitle files of every film of this kind for this device leave the library. The films are untouched.',
  'regression/undo': 'Removed: the subtitle file is hidden from the library (gone after the next library scan).', // then the film (doneWord)
  'regression/dismiss': 'Kept: the subtitle file stays, and nothing asks about it again.'};
const doneWord = (d, r) => ((srtOf(d, (DUNDO[d.id] || {}).fx) && SRTDONE[d.kind + '/' + r]) || DDONE[d.kind + '/' + r] || 'Answered.') +
  (r === 'undo' && (DUNDO[d.id] || {}).done ? ' ' + DUNDO[d.id].done : '');
// The one filled button of a decision: the answer its question leads to. A test has none: its
// answers stay equal outlined buttons, as on the Activity screen; nor has a wrong card (a menu, cheapest first).
const DPRIMARY = {plan: 'approve', lossy: 'approve', when_now: 'approve', regression: 'undo', error: 'retry', release: 'tonight', purge_conflict: 'dismiss'};
// Where an answer leads next, by the kind of the decision it opened.
const NEXTWORD = {regression: 'Undo this fix?', wrong: 'What may help', release: 'Fix the rest of this kind'};
// The same, when the card it opened is an SRT sidecar's: its subtitles are removed, not a fix undone.
const SRTNEXT = {regression: 'Remove these subtitles?'};
const nextWord = g => (srtAsk(g) && SRTNEXT[g.kind]) || NEXTWORD[g.kind];
const planOpen = p => p.state === 'proposed' || p.state === 'approved' || p.state === 'running';
const devName = id => { const d = S.devices.find(x => x.id === id); return d ? esc(d.name) : 'a device no longer kept'; };
// Who proposed or answered, in plain words: "you" when it was the sign-in of
// this page, and the client by what it is (the caller's own label, recorded,
// never trusted): "Proposed by you (web page)", "bot (agent, AI agent)".
const CLIENTWORD = {web: 'web page', cli: 'command line', mcp: 'AI agent', telegram: 'Telegram', api: 'API'};
const byWho = a => {
  const c = a.client ? esc(CLIENTWORD[a.client] || a.client) : '';
  if (a.token_name && S.me && a.token_name === S.me.name) return 'you' + (c ? ` <span class="mut">(${c})</span>` : '');
  const tail = [a.token_name && a.role ? esc(a.role) : '', c].filter(Boolean).join(', ');
  return esc(a.token_name || a.role || 'unknown') + (tail ? ` <span class="mut">(${tail})</span>` : '');
};
const decisionHref = id => '#/decisions/' + esc(encodeURIComponent(id));
// The open decisions, newest first, or null when this server keeps none or does not answer.
async function openDecisions() {
  try { return (await api('/decisions?state=open&limit=200')).decisions || []; } catch (e) { return null; }
}
// The 200 open decisions that waited longest, oldest first, and how many are open in all
// ({ds, total}), or null when this server keeps none or does not answer.
async function longestOpen() {
  try {
    const r = await api('/decisions?state=open&order=oldest&limit=200'), ds = r.decisions || [];
    return {ds, total: Math.max(ds.length, r.total || 0)};
  } catch (e) { return null; }
}
// The latest plans, null when this server keeps none, or the error.
async function plansList(limit = 10) {
  try { return (await api('/plans?limit=' + limit)).plans || []; } catch (e) { return e.code === 'plans_unavailable' ? null : e; }
}
// extra carries what some answers take besides: symptom, remind_on, when, lossy_yes.
function resolveDecision(id, resolution, planHash, extra) {
  return api('/decisions/' + encodeURIComponent(id) + '/resolve', {method: 'POST', json: Object.assign(planHash ? {resolution, plan_hash: planHash} : {resolution}, extra)});
}
// What an answer's second step asked for, read from the box that holds its buttons.
function answerExtra(box, r) {
  const x = {}, at = s => box ? box.querySelector(s) : null;
  const sym = at('[data-x=symptom]'), day = at('[data-x=remind]'), wh = at('[data-x=when]');
  if (r === 'something_wrong' && sym) x.symptom = sym.value;
  if (r === 'didnt_watch' && day && day.value) x.remind_on = new Date(day.value + 'T09:00:00').toISOString();
  if (r === 'release_untested' && wh) x.when = wh.value;
  if (box && (r === 'release_untested' || r === 'tonight' || r === 'now_when_idle')) {
    const yes = Array.from(box.querySelectorAll('input[data-lossy]:checked')).map(i => i.dataset.lossy);
    if (yes.length) x.lossy_yes = yes;
  }
  return x;
}
// Answers decision d with resolution r, the plan p as the person read it; the result in words
// ({cls, text, link, next}): what happened, or why it was refused. Shared by the decision page and Home.
// An answer that leaves the decision open says why in the server's words: a test the server did
// not see play directly is not confirmed (unconfirmed_words), and nothing was remembered.
async function answerDecision(d, r, p, extra) {
  try {
    // The plan as the person read it: an approval of a plan that changed since is refused.
    const nd = (await resolveDecision(d.id, r, p ? p.plan_hash : '', extra)) || {};
    const kept = nd.state === 'open';
    // A hide or a removal says what the server counted (it may have found nothing to remove), never the button's promise.
    const counted = (r === 'hide_copy' || r === 'hide_kind') && nd.answered === r && nd.answer_words;
    const m = {cls: kept && nd.unconfirmed_reason ? 'warn' : 'ok',
      text: kept && nd.unconfirmed_words ? nd.unconfirmed_words + ' Nothing was remembered; the test stays open.' : (kept && nd.answer_words) || counted || doneWord(d, r)};
    // Where a test's answer leads: the undo a stopped whole-plan test offers, what may help after
    // something was wrong, the release of the rest after a confirmed test.
    const next = {stop: ['regression', 'wrong'], something_wrong: ['regression', 'wrong'], played_right: ['release']}[r];
    const recipe = kindOf(d, p), legacy = d.kind === 'canary' && (!recipe || (p && p.mode === 'whole_plan'));
    if (legacy && r === 'played_right') m.text = DDONE['canary/continue']; // a whole-plan test remembers nothing
    if (legacy && r === 'release_untested') m.text = 'Released: the rest of this plan runs at the next opening, without a check of ' + (srtAsk(d) ? 'these subtitles.' : 'this copy.');
    if (d.kind === 'canary' && next && !kept) {
      // The undo and what-may-help cards name this test copy; the release of the rest is the plan's
      // one card for the kind, which an earlier test of the kind may have opened already.
      const open = await openDecisions(), g = (open || []).find(x => next.includes(x.kind) &&
        (x.kind === 'release' && !legacy ? x.plan_id === d.plan_id && x.recipe === recipe : x.fix_id === d.fix_id));
      if (g) { m.link = decisionHref(g.id); m.next = nextWord(g); }
      else if (r === 'played_right' && !legacy && !heldOf(p, recipe).length) m.text = 'Confirmed: your device remembers that this kind of fix plays right there. No other film of this kind waits in this plan.';
      else if (r === 'played_right' && !legacy && open) m.text = 'Confirmed: your device remembers that this kind of fix plays right there. The other films of this kind follow by themselves in your fix hours.';
    }
    // A release says what it did, from the plan as it is now: only films queued or further count as
    // going; the others changed since file analysis, were refused, or wait for their own lossy yes.
    if (!kept && !legacy && p && recipe && (d.kind === 'release' && r !== 'later' || r === 'release_untested')) {
      const was = heldOf(p, recipe).map(i => i.source_id);
      const now = await api('/plans/' + encodeURIComponent(p.id)).catch(() => null);
      if (now && was.length) {
        const its = (now.items || []).filter(i => was.includes(i.source_id)), of = st => its.filter(i => i.state === st);
        const GOES = {approved: 1, queued: 1, running: 1, done: 1};
        const went = its.filter(i => GOES[i.state]).length, stale = of('stale').length, pending = of('pending').length, refused = of('refused');
        const rest = [stale ? `${plural(stale, 'film')} changed since file analysis (analyse again to fix ${stale === 1 ? 'it' : 'them'})` : '',
          refused.length ? `${plural(refused.length, 'film')} refused: ${refused.map(i => `${i.title || i.source_id} — ${i.reason || 'refused'}`).join('; ')}` : '',
          pending ? `${plural(pending, 'lossy film')} ${pending === 1 ? 'waits' : 'wait'} for its own yes` : ''].filter(Boolean).join('. ');
        if (!went) Object.assign(m, {cls: 'warn', text: `Nothing was queued. ${rest}.`});
        else if (rest) m.text += ` Not queued: ${rest}.`;
      }
    }
    return m;
  } catch (e) {
    return {cls: 'bad', text: e.code === 'plan_changed' ? 'The plan changed while you were reading it (a file changed, or someone answered first). It is shown again as it is now; look at it before you answer.' : e.message};
  }
}
// The result of the last answer, with the next card it opened (the undo of a stopped test's copy,
// what may help, the release of the rest).
const answerMsg = m => `${esc(m.text)}${m.link ? ` <a href="${m.link}">${esc(m.next || 'Undo this fix?')} →</a>` : ''}`;
// ---- Tests of a kind: second steps, details, lossy yes ----------------------------------
// The kind of fix (recipe) a decision is about: its own, or its test film's in the plan.
const kindOf = (d, p) => d.recipe || ((p && (p.items || []).find(i => i.fix_id && i.fix_id === d.fix_id)) || {}).recipe || '';
const heldOf = (p, recipe) => p && recipe ? (p.items || []).filter(i => i.recipe === recipe && i.state === 'held') : [];
// Lossy films of a kind need their own yes: a box each, ticked by the person on the same card, saying
// what it loses.
function lossyBoxes(p, recipe) {
  const ly = heldOf(p, recipe).filter(needsYes);
  if (!ly.length) return '';
  return `<div class="small" style="margin-top:8px">Lossy films need their own yes. Tick the ones this click approves; the rest keep waiting under the plan's decision.` +
    ly.map(it => `<label class="small" style="display:block"><input type="checkbox" data-lossy="${esc(it.source_id)}"> ${esc(it.title || it.source_id)} <span class="warn">— loses ${esc(it.loss || 'some picture data')}</span></label>`).join('') + `</div>`;
}
// Answers that cannot apply are not offered: no waiting film to release or test, no copy to hide, and no
// undo unless the server says it can run (fx: the fix the decision is about, once loaded).
const offered = (d, p, r, fx) => !(r === 'undo' && !(fx && undoable(fx))) && !(r === 'release_untested' && !heldOf(p, kindOf(d, p)).length) && !(r === 'test_another' && !d.held) && !(r === 'hide_copy' && !d.fix_id);
// Answers that take a second step before they go (a symptom, a day, when, or a plain "are you sure"),
// and the step open on each decision: {decision id: resolution}.
const STEPPED = {something_wrong: 1, didnt_watch: 1, release_untested: 1, dont_offer: 1, hide_copy: 1, hide_kind: 1};
const DSTEP = {};
const firstStep = (d, r, b) => { if (!STEPPED[r] || b.dataset.sure) return false; DSTEP[d.id] = r; return true; };
const inDays = n => new Date(Date.now() + n * 864e5).toISOString().slice(0, 10);
// The files hiding or removing a whole kind takes out of the library, by name (the API sends at most
// ten, sorted), and how many more it counts: the list the person sees before answering.
function kindFiles(d) {
  const ns = d.copy_names || [], more = (d.copies || 0) - ns.length;
  if (!ns.length) return '';
  return `<ul class="mono" style="margin:6px 0">${ns.map(n => `<li>${esc(n)}</li>`).join('')}</ul>${more > 0 ? `<div>and ${more} more</div>` : ''}`;
}
function stepHTML(d, p, r) {
  const n = heldOf(p, kindOf(d, p)).length;
  let h;
  if (r === 'something_wrong') h = `<label>What was wrong?</label>${symptomSelect(srtAsk(d))}<div class="mut small" style="margin-top:4px">The films of this kind then wait on this device; other kinds go on. A card says what may help. Nothing is hidden or deleted on its own.</div>`;
  else if (r === 'didnt_watch') h = `<label>Remind me on</label><input type="date" data-x="remind" value="${inDays(3)}" min="${inDays(1)}" aria-label="Reminder day"><div class="mut small" style="margin-top:4px">The test keeps waiting with no deadline; one reminder comes that day.</div>`;
  else if (r === 'release_untested') h = `<div>Fix the remaining ${plural(n, 'film')} of this kind without a test. Your device remembers the kind as not tested, so the next plan with it offers a test again.</div>
    <label>When</label><select data-x="when" aria-label="When"><option value="tonight">Tonight, in your fix hours</option><option value="now_when_idle">Now, when the server is idle</option></select>${lossyBoxes(p, kindOf(d, p))}`;
  else if (r === 'dont_offer') h = `Stop offering this fix for this device: its ${plural(d.held || 0, 'waiting film')} are refused, and the device remembers it does not work there. Devices → clear it to offer it again.`;
  else if (r === 'hide_copy' && srtAsk(d)) h = `Remove these subtitles: the subtitle file leaves the library at once and ${esc(purgeWords(-1))}. The film is untouched.`;
  else if (r === 'hide_kind' && srtAsk(d)) h = `Remove the subtitles of every film of this kind made for this device (${plural(d.copies || 0, 'subtitle file')}): they leave the library at once and stay on disk under hidden names until a retention purge deletes them, the library's retention days after the undo at the earliest: one you start, or the automatic purge on a library you gave that consent. The films are untouched.${kindFiles(d)}`;
  else if (r === 'hide_copy') h = `Hide this copy: it leaves the library at once and ${esc(purgeWords(-1))}. ${origStays()}`;
  else h = `Hide every copy of this kind made for this device (${plural(d.copies || 0, 'copy', 'copies')}, <span class="mono">${gb(d.copy_bytes)}</span>): they leave the library at once and stay on disk under hidden names until a retention purge deletes them, the library's retention days after the undo at the earliest: one you start, or the automatic purge on a library you gave that consent. ${origStays()}${kindFiles(d)}`;
  return `<div class="card banner small" style="margin-top:8px">${h}<div class="row" style="margin-top:6px"><button data-dres="${esc(r)}" data-sure="1">${esc(resWord(d, r))}</button><button class="ghost" data-dstep-no="1">Not now</button></div></div>`;
}
// The remainder a release would fix now: films, size, nights, how many are lossy or get an added audio track.
const remainderLine = m => `${plural(m.films || 0, 'film')} · <span class="mono">${gb(m.bytes)}</span> · about ${plural(m.nights || 0, 'night')}${m.lossy ? ` · ${m.lossy} lossy (each needs its own yes)` : ''}${m.additive ? ` · ${m.additive} with an added audio track` : ''}`;
// The test of an SRT file beside a film: the film itself plays, and these are the subtitles to turn on.
const sidecarSubs = d => d.seen.version ? `the external subtitles <b>${esc(d.seen.version)}</b>` : 'the new external SRT subtitles';
const findSubs = d => `<details class="small" style="margin-top:6px"><summary>Help me find the subtitles</summary>Open the film itself in your media server's app on ${d.seen.device ? esc(d.seen.device) : 'your device'}: the subtitles are a file beside it, so there is no other version to choose. Start it, open the player's subtitle menu and turn on ${sidecarSubs(d)}. If the menu does not list them, close the film and open it again.</details>`;
// "Help me find the copy": a note on a test's card, not an answer.
const findHelp = d => d.seen && d.seen.sidecar ? findSubs(d) : d.seen && d.seen.in_place ? `<details class="small" style="margin-top:6px"><summary>Help me find the copy</summary>The copy took the original's name: open the film as you always do in your media server's app on ${d.seen.device ? esc(d.seen.device) : 'your device'}. If you stopped it part-way before the fix, start it from the beginning.</details>` : `<details class="small" style="margin-top:6px"><summary>Help me find the copy</summary>${d.seen && d.seen.separate
  ? `Your media server lists the copy as a title of its own, next to the original${d.seen.version ? ` (named <b>${esc(d.seen.version)}</b>)` : ''}. Open that title in its app on ${d.seen.device ? esc(d.seen.device) : 'your device'} and play it — not the original's title.`
  : `Open the film in your media server's app on ${d.seen && d.seen.device ? esc(d.seen.device) : 'your device'} and choose its version${d.seen && d.seen.version ? ` named <b>${esc(d.seen.version)}</b>` : ''} (often under "Version" or the "…" menu, before you press play). If the film shows only one version, look for the copy as a title of its own next to the original; if it is not there either, the server has not listed the copy yet: wait for its next library scan.`}</details>`;
// What a decision of the per-kind flow adds to its page: a test's version to pick, the films that
// wait for it and why an answer did not count; a release's remainder; a wrong card's symptom and advice.
function decisionDetail(d, p) {
  let h = d.kind_name ? `<div class="small" style="margin-top:6px">Kind of fix: ${esc(d.kind_name)}</div>` : '';
  if (d.kind === 'canary') {
    const n = heldOf(p, kindOf(d, p)).length;
    if (d.seen && d.seen.sidecar) h += `<div class="small" style="margin-top:6px">On ${d.seen.device ? esc(d.seen.device) : 'your device'}, open the film itself and turn on ${sidecarSubs(d)}. Two minutes and one jump ahead is enough.</div>`;
    else if (d.seen && d.seen.in_place) h += `<div class="small" style="margin-top:6px">On ${d.seen.device ? esc(d.seen.device) : 'your device'}, open the film itself and start it from the beginning: the copy took its name. Two minutes and one jump ahead is enough.</div>`;
    else if (d.seen && d.seen.separate) h += `<div class="small" style="margin-top:6px">On ${d.seen.device ? esc(d.seen.device) : 'your device'}, open the copy's own title${d.seen.version ? ` <b>${esc(d.seen.version)}</b>` : ''} next to the original. Two minutes and one jump ahead is enough.</div>`;
    else if (d.seen && d.seen.version) h += `<div class="small" style="margin-top:6px">On ${d.seen.device ? esc(d.seen.device) : 'your device'}, pick the version <b>${esc(d.seen.version)}</b>. Two minutes and one jump ahead is enough.</div>`;
    if (n) h += `<div class="small">${plural(n, 'film')} of this kind wait for this test.</div>`;
    if (d.unconfirmed_words) h += `<div class="warn small" style="margin-top:6px"><b>Not counted as a test:</b> ${esc(d.unconfirmed_words)} Nothing was remembered. Watch the copy again (the test stays open), say something was wrong${n ? `, or fix the remaining ${plural(n, 'film')} anyway, untested` : ''}.</div>`;
    h += findHelp(d);
  }
  if (d.kind === 'release' && d.remainder) h += `<div style="margin-top:6px">Left to fix: <b>${remainderLine(d.remainder)}</b></div>
    <div class="mut small">This click approves them. The approval lapses seven days after it, only until the first of them starts; once started, the kind runs to its end and you can still stop it.</div>`;
  if (d.kind === 'wrong') {
    if (d.symptom_words) h += `<div style="margin-top:6px">What was wrong: <b>${esc(d.symptom_words)}</b></div>`;
    if ((d.advice || []).length) h += `<div class="small" style="margin-top:6px">What may help, cheapest first:<ol style="margin:4px 0 0 18px;padding:0">${d.advice.map(x => `<li>${esc(x)}</li>`).join('')}</ol></div>`;
    const made = srtAsk(d) ? `${plural(d.copies || 0, 'subtitle file')} of it were made` : `${plural(d.copies || 0, 'copy', 'copies')} of it were made (<span class="mono">${gb(d.copy_bytes)}</span>)`;
    h += `<div class="mut small" style="margin-top:6px">${plural(d.held || 0, 'film')} of this kind wait on this device; ${made}. Nothing is hidden or deleted on its own.</div>`;
  }
  if (d.answered && d.answer_words && !d.unconfirmed_words) h += `<div class="small" style="margin-top:6px">Your answer: ${esc(d.answer_words)}${d.answered_at ? ' · ' + esc(when(d.answered_at)) : ''}</div>`;
  return h;
}
// A plan in one line: its files, how many are lossy or get an added audio track, their size.
function planSize(p) {
  const items = p.items || [], lossy = items.filter(i => i.action_class === 'lossy').length, adds = items.filter(i => i.action_class === 'additive').length;
  const of = [lossy ? `${lossy} lossy` : '', adds ? `${adds} with an added audio track` : ''].filter(Boolean).join(', ');
  return `${plural(items.length, 'file')}${of ? ` (${of})` : ''} · <span class="mono">${gb(items.reduce((t, i) => t + (i.size || 0), 0))}</span>`;
}
// Home's "Needs you" inbox: the open decisions as cards, the one waiting longest first (the
// server's oldest 200 when more are open), with its plan's device, its file or its plan, how long
// it waits, its primary answer (a canary's two equal ones) and a link to its page. The true count
// is the list's heading. INBOX holds what the cards were drawn from; INMSG the last answer's result.
let INBOX = null, INMSG = null;
async function inboxData() {
  const page = (await longestOpen()) || {ds: [], total: 0}, ds = page.ds;
  // The plans of the decisions, and of the test copies whose question has not opened (their way forward).
  const waits = ((S.fixes || {}).fixes || []).filter(x => x.state === 'done' && x.canary_state === 'waiting').map(x => x.plan_id);
  const ids = [...new Set(ds.map(d => d.plan_id).concat(waits).filter(Boolean))], plans = {}, fixes = {};
  const ps = await Promise.all(ids.map(id => api('/plans/' + encodeURIComponent(id)).catch(() => null)));
  ps.forEach((p, i) => { if (p) plans[ids[i]] = p; });
  if (ds.some(d => d.fix_id)) { try { for (const x of (await api('/fixes')).fixes || []) fixes[x.id] = x; } catch (e) {} }
  // Reading a plan brings it up to date, which may close its decisions (an approval that lapsed):
  // keep only those still open on the plan as just read.
  const live = ds.filter(d => !plans[d.plan_id] || (plans[d.plan_id].decisions || []).some(x => x.id === d.id && x.state === 'open'));
  // The true count, less those just closed.
  return {ds: live, total: Math.max(live.length, page.total - (ds.length - live.length)), plans, fixes};
}
// The answers a card offers: the primary one, or a canary's two.
// A plan card whose plan also has lossy files waiting offers "lossless only": its question is about the
// others, and the lossy ones have their own card (and the full page).
// A regression card whose copy cannot be undone now offers to keep it.
function cardAnswers(d, p, fx) {
  const lossyWaits = d.kind === 'plan' && p && (p.items || []).some(i => needsYes(i) && i.state === 'pending');
  const primary = lossyWaits ? 'lossless_only' : DPRIMARY[d.kind];
  // A test card carries all its answers and their follow-ups, a wrong card its options; a release
  // card its two ways to go (later is on its page).
  if (d.kind === 'release') return (d.resolutions || []).filter(r => r !== 'later');
  if (d.kind === 'regression' && !offered(d, p, 'undo', fx)) return (d.resolutions || []).filter(r => r === 'dismiss');
  return (d.resolutions || []).filter(r => d.kind === 'canary' || d.kind === 'wrong' || r === primary);
}
// What a test copy (srt: new subtitles) whose question has not opened waits for, and what helps: the media
// server's library scan, in the words of the server this service reads.
const SCANHOW = {jellyfin: 'Scan the library in Jellyfin (Dashboard → Libraries → Scan)',
  emby: 'Scan the library in Emby (Manage Emby Server → Library → Scan Library Files)',
  plex: "Scan the library in Plex (the library's … menu → Scan Library Files)"};
const listWaitWords = srt => `Waiting for your media server to list ${srt ? 'the new subtitles' : 'the copy'}. ${SCANHOW[((S.settings || {}).media_server || {}).kind] || 'Scan the library in your media server'} or wait for its scheduled scan.`;
// A test whose copy is made and nobody has answered yet (its question may not have opened).
const testWaits = it => !!it && (it.result || {}).state === 'done' && (it.result || {}).canary_state === 'waiting';
// "Fix the remaining M anyway, untested" (user-flow-v1 condition 7): every waiting test offers it from the
// moment its copy is made, also before the media server lists the copy and its question opens. A first
// click says what it does; the second sends POST /plans/{id}/release-untested. USTEP: {plan id/kind: 1}
// while that step is open.
const USTEP = {};
const untestedWord = n => `Fix the remaining ${plural(n, 'film')} anyway, untested`;
function untestedNowHTML(p, recipe) {
  const held = heldOf(p, recipe), n = held.length;
  if (!n || S.me.role !== 'owner' || !planOpen(p)) return '';
  const at = `data-uplan="${esc(p.id)}" data-ukind="${esc(recipe)}" data-uheld="${esc(held.map(i => i.source_id).join('\n'))}"`;
  if (!USTEP[p.id + '/' + recipe]) return `<div class="row" style="margin-top:6px"><button class="outline small" data-unow ${at}>${esc(untestedWord(n))}</button></div>`;
  return `<div class="card banner small ustep" style="margin-top:6px">Fix the remaining ${plural(n, 'film')} of this kind without a test. Your device remembers the kind as not tested, so the next plan with it offers a test again.${held.some(i => i.action_class === 'lossy') ? ' A lossy film still waits for its own yes on the plan.' : ''}
    <div class="row" style="margin-top:6px"><button data-unow-go="tonight" ${at}>Fix them tonight</button><button class="outline" data-unow-go="now_when_idle" ${at}>Fix them now, when the server is idle</button><button class="ghost" data-unow-no ${at}>Not now</button></div><div class="umsg small"></div></div>`;
}
// Wires the buttons untestedNowHTML drew under root: again redraws, done reads the data again; done is
// given the warning when nothing was queued (Home shows it after its redraw), and with done left as
// again the warning stays on the card instead.
const UNQUEUED = 'Nothing was queued: the films of this kind changed since file analysis, were refused, or wait for their own lossy yes. Open the plan to see each one.';
function wireUntestedNow(root, again, done) {
  const key = b => b.dataset.uplan + '/' + b.dataset.ukind;
  root.querySelectorAll('button[data-unow]').forEach(b => b.onclick = () => { USTEP[key(b)] = 1; again(); });
  root.querySelectorAll('button[data-unow-no]').forEach(b => b.onclick = () => { delete USTEP[key(b)]; again(); });
  root.querySelectorAll('button[data-unow-go]').forEach(b => b.onclick = async () => {
    b.closest('.ustep').querySelectorAll('button').forEach(x => x.disabled = true);
    try {
      const p = await api('/plans/' + encodeURIComponent(b.dataset.uplan) + '/release-untested', {method: 'POST', json: {recipe: b.dataset.ukind, when: b.dataset.unowGo}});
      delete USTEP[key(b)]; await loadJobs();
      // Say what it did, from the plan the answer returns, for the films this card held: one that changed
      // since file analysis, was refused or waits for its own lossy yes did not go.
      const GOES = {approved: 1, queued: 1, running: 1, done: 1}, was = new Set(b.dataset.uheld.split('\n'));
      const its = ((p && p.items) || []).filter(i => was.has(i.source_id));
      const warn = its.length && !its.some(i => GOES[i.state]) ? UNQUEUED : '';
      if (done) return done(warn);
      if (warn) {
        const m = b.closest('.ustep').querySelector('.umsg'); m.className = 'umsg warn small'; m.textContent = warn;
        return;
      }
      again();
    } catch (e) {
      b.closest('.ustep').querySelectorAll('button').forEach(x => x.disabled = false);
      const m = b.closest('.ustep').querySelector('.umsg'); m.className = 'umsg bad small'; m.textContent = e.message;
    }
  });
}
// A decision on Home: its question, one sentence, the answers most people need; the rest under "More".
const HOMEASK = {canary: 'Did the test film play right?', wrong: 'What should happen now?', release: 'Fix the rest like this one?', error: 'Try this film again?',
  regression: 'Undo this fix?', lossy: 'Approve fixes that lose something?', plan: 'Approve these fixes?', when_now: 'Fix outside your hours?', purge_conflict: 'Continue deleting?'};
// Why a test film is asked about, and how often.
const WHYTEST = 'Only you can see the picture. We ask once per kind of problem, then fix the rest.';
function homeDecision(d, p, fx) {
  const dev = d.seen && d.seen.device ? esc(d.seen.device) : d.device_id ? devName(d.device_id) : 'your device', film = fx ? `<b>${esc(fx.title || fx.source_id)}</b>` : '';
  let text = esc(cardQ(d, fx) || '');
  if (d.kind === 'canary') text = srtAsk(d) ? `Play ${film || 'it'} on ${dev} with ${sidecarSubs(d)}.` : d.seen && !d.seen.direct && !d.seen.in_place && d.seen.version ? `Play ${film || 'it'} on ${dev}, version <b>${esc(d.seen.version)}</b>.` : d.seen && d.seen.direct && d.seen.direct.player ? `${film || 'It'} played directly on ${esc(d.seen.direct.player)}.` : `Play ${film || 'it'} on ${dev} for two minutes.`;
  else if (d.kind === 'release' && d.remainder) text = `${film ? film + ' played right. ' : ''}Left: ${remainderLine(d.remainder)}.`;
  else if (film) text = `${film}. ${text}`;
  else if (p) text = `${planSize(p)}. ${text}`;
  let h = `<div data-did="${esc(d.id)}"><h2>${d.kind === 'regression' && !offered(d, p, 'undo', fx) ? 'This copy plays worse' : HOMEASK[d.kind] || esc(dkind(d))}</h2><p class="mut">${text}</p>${d.kind === 'canary' ? `<p class="mut">${WHYTEST}</p>` : ''}${(d.advice || []).length ? `<p>Try first: ${esc(d.advice[0])}</p>` : ''}${d.unconfirmed_words ? `<p class="warn" role="alert">${esc(d.unconfirmed_words)}</p>` : ''}`;
  if (DSTEP[d.id] || DUNDO[d.id]) return h + decisionButtons(d, cardAnswers(d, p, fx), p, fx) + '</div>';
  const all = cardAnswers(d, p, fx), first = d.kind === 'canary' ? all.filter(r => r === 'played_right' || r === 'something_wrong' || r === 'continue' || r === 'stop') : d.kind === 'release' ? all : all.slice(0, 1), more = all.filter(r => !first.includes(r));
  if ((d.kind === 'plan' || d.kind === 'lossy') && !p) h += '<p class="mut">Its plan could not be read.</p>';
  else h += decisionButtons(d, first, p, fx);
  return h + `<details class="small"><summary>More</summary>${more.length ? decisionButtons(d, more, p, fx) : ''}<a href="${decisionHref(d.id)}">See it in full</a></details></div>`;
}
function inboxHTML(ib) {
  // A "played right" that did not count is said once, on its card.
  const said = INMSG && INMSG.cls === 'warn' && ib && ib.ds.length && ib.ds[0].unconfirmed_words;
  const h = INMSG && !said ? `<p class="${INMSG.cls}" role="status">${answerMsg(INMSG)}</p>` : '';
  if (!ib || !ib.ds.length) return h || '<h2>Nothing else to answer</h2>';
  const d = ib.ds[0];
  return h + homeDecision(d, ib.plans[d.plan_id], ib.fixes[d.fix_id]) + (ib.total > 1 ? `<p class="small"><a href="#/decisions">${plural(ib.total - 1, 'more question')}</a></p>` : '');
}
// Draws the inbox into #inbox and wires its buttons; an answer reads the list again.
function drawInbox() {
  const el = $('#inbox'); if (!el || !INBOX) return;
  el.innerHTML = inboxHTML(INBOX);
  el.querySelectorAll('button[data-dres]').forEach(b => b.onclick = async () => {
    const d = INBOX.ds.find(x => x.id === b.closest('[data-did]').dataset.did); if (!d) return;
    const r = b.dataset.dres, fx = INBOX.fixes[d.fix_id] || null;
    if (r === 'undo' && !b.dataset.sure) { b.disabled = true; DUNDO[d.id] = await undoAsk(fx); drawInbox(); return; }
    if (firstStep(d, r, b)) { drawInbox(); return; }
    const extra = answerExtra(b.closest('[data-did]'), r);
    el.querySelectorAll('button[data-dres]').forEach(x => x.disabled = true);
    INMSG = await answerDecision(d, r, INBOX.plans[d.plan_id] || null, extra);
    delete DSTEP[d.id];
    delete DUNDO[d.id];
    await showInbox();
  });
  el.querySelectorAll('button[data-dundo-no]').forEach(b => b.onclick = () => { delete DUNDO[b.closest('[data-did]').dataset.did]; drawInbox(); });
  el.querySelectorAll('button[data-dstep-no]').forEach(b => b.onclick = () => { delete DSTEP[b.closest('[data-did]').dataset.did]; drawInbox(); });
  wireUntestedNow(el, drawInbox, warn => { INMSG = warn ? {cls: 'warn', text: warn} : {cls: 'ok', text: DDONE['canary/release_untested']}; showInbox(); });
}
async function showInbox() { INBOX = await inboxData(); drawInbox(); }
// One plan on the Activity screen: who proposed it, its state, how far it is, what it waits for,
// the decision it needs, and a cancel while it is open.
function planRow(p) {
  const s = PLANSTATE[p.state] || ['', esc(p.state)], items = p.items || [];
  const done = items.filter(i => (i.result || {}).state === 'done' || i.state === 'done').length;
  let body = `<div class="mut small">Proposed by ${byWho(p.created_by || {})} · ${esc(when(p.created_at))} · ${p.when === 'now' ? 'asks to run now' : 'runs in your fix hours'}</div>`;
  body += `<div class="small">${planSize(p)} · ${done} of ${items.length} done</div>`;
  if (p.canary) body += `<div class="small${p.canary.state === 'failed' ? ' warn' : ''}">${esc(canaryWord(p.canary.state, p.canary.by, p, srtCanary(p)))}</div>`;
  if (p.waiting && planOpen(p)) body += waitLine(FIXWAIT[p.waiting.reason] || p.waiting.detail || p.waiting.reason);
  const ds = p.decisions || [];
  if (ds.length) body += `<div><a class="warn" href="${decisionHref(ds[0].id)}"><b>Needs you: ${esc(dkind(ds[0]))} →</b></a></div>`;
  if (planOpen(p)) body += `<div style="margin-top:6px"><button class="ghost small" data-plan-cancel="${esc(p.id)}">Cancel this plan</button></div>`;
  return `<div class="st ${s[0]} wrow"><div class="wh"><span class="sw">${s[1]}</span><a class="tt" href="${planHref(p.id)}">Plan for ${devName(p.device_id)}</a><span class="wm">${esc(when(p.updated_at))}</span></div>${body}</div>`;
}
const planHref = id => '#/plans/' + esc(encodeURIComponent(id));
// A per-kind plan by kind of fix (test-first or untested): the kind's test film and how it stands,
// the films that wait for it, those released after it, those queued because the device confirmed the
// kind, and those refused because it does not work there. On a waiting test the owner may let the rest
// go untested (the test's own decision), or, before the test starts, make another waiting film the test.
const FIXKIND = {dv_p7_to_p81: 'The TV needs Dolby Vision profile 8.1', hdr10plus_to_hdr10: 'The TV needs HDR10 instead of HDR10+',
  remux_to_mkv: 'The TV needs another file type', add_eac3_track: 'The TV needs a compatible audio track',
  srt_sidecar: 'The TV needs SRT subtitles'};
const STARTED = {running: 1, done: 1, undone: 1}; // a failed test made no copy: another film may test the kind
// The kind's test as it stands now: the one an open question is about, else one that has not ended,
// else one that passed, else one that ended without a copy (another film may take its place), else
// any — the newest first within each. Items keep proposal order and a second test after "test
// another" is picked by size, so its place in the list says nothing about which test is current.
const ENDED = {done: 1, failed: 1, refused: 1, undone: 1, cancelled: 1, rejected: 1, stale: 1, expired: 1};
const NOCOPY = {failed: 1, refused: 1, cancelled: 1, rejected: 1, stale: 1, expired: 1};
function activeTest(its, p) {
  const tests = its.filter(i => i.test);
  const open = tests.find(i => i.fix_id && (p.decisions || []).some(x => x.kind === 'canary' && x.fix_id === i.fix_id && x.state === 'open'));
  if (open) return open;
  const st = i => (i.result || {}).state || i.state;
  const rank = i => i.canary_state === 'waiting' || !ENDED[st(i)] ? 4 : (i.result || {}).canary_state === 'passed' || i.canary_state === 'passed' ? 3 : NOCOPY[st(i)] ? 2 : 1;
  const when = i => Date.parse((i.result || {}).finished_at || i.approved_at || '') || 0;
  return tests.slice().sort((a, b) => rank(b) - rank(a) || when(b) - when(a))[0];
}
// Films of a kind queued with no first-copy check: without a test (an untested plan, or "fix the rest
// untested"), released after the kind's test was confirmed, or confirmed by the device beforehand.
const freeWord = (p, test) => (p.mode === 'untested' && !test) || (test && (test.result || {}).canary_by === 'untested') ? 'without a test' : test ? 'released' : 'confirmed';
function kindSections(p, inline) {
  if (p.mode !== 'test_first' && p.mode !== 'untested') return '';
  const by = {}, owner = S.me.role === 'owner';
  for (const it of p.items || []) if (it.recipe) (by[it.recipe] = by[it.recipe] || []).push(it);
  // inline: under the plan's row on Activity → Plans, without a heading of its own.
  let h = inline ? `<div class="fd">` : `<h2>By kind of fix</h2><div class="card wlist">`;
  if (p.mode === 'untested' && !(p.items || []).some(i => i.test)) h += `<div class="mut small">Fixed without a test (you chose "Fix everything without a test"); nothing is remembered for the device.</div>`;
  for (const k of Object.keys(by)) {
    const its = by[k], test = activeTest(its, p), held = its.filter(i => i.state === 'held');
    const free = its.filter(i => i.no_canary), refused = its.filter(i => i.state === 'refused');
    const td = test && (p.decisions || []).find(x => x.kind === 'canary' && x.fix_id && x.fix_id === test.fix_id && x.state === 'open');
    const n = [test ? 'test 1' : '', held.length ? `waiting ${held.length}` : '', free.length ? `${freeWord(p, test)} ${free.length}` : '',
      refused.length ? `does not work ${refused.length}` : ''].filter(Boolean).join(' · ');
    let b = `<div class="small mut">${esc(n)}</div>`;
    if (test) {
      const st = test.result ? (STATE[test.result.state] || ['', test.result.state])[1] : (ITEMSTATE[test.state] || test.state);
      b += `<div class="small"><b>Test:</b> <span class="tt">${esc(test.title || test.source_id)}</span> — ${esc(test.canary_state ? canaryWord(test.canary_state, (test.result || {}).canary_by, p, isSrt(test)) : st)}</div>`;
      if (td) b += `<div class="small"><a href="${decisionHref(td.id)}">Answer the test →</a>${owner && held.length ? ` · <a href="${decisionHref(td.id)}" data-untested="${esc(td.id)}">${esc(untestedWord(held.length))} →</a>` : ''}</div>`;
      // The copy is made but the media server has not listed it: no question yet, the same way forward.
      else if (testWaits(test)) b += `<div class="small">${esc(listWaitWords(isSrt(test)))}</div>${untestedNowHTML(p, k)}`;
      if (owner && held.length && planOpen(p) && !(test.result && STARTED[test.result.state])) b += `<div class="row small" style="margin-top:6px"><select data-swap-pick aria-label="Another film to test">${held.map(i => `<option value="${esc(i.source_id)}">${esc(i.title || i.source_id)} · ${gb(i.size)}</option>`).join('')}</select><button class="small ghost" data-swap>Test this film instead</button></div>`;
    } else if (free.length && p.mode === 'test_first') b += `<div class="small ok">Your device confirmed this kind: no test needed.</div>`;
    if (held.length) b += `<div class="small">Waiting for the test: ${held.map(i => esc(i.title || i.source_id)).join(', ')}</div>`;
    if (refused.length) b += `<div class="small warn">Does not work on this device: ${refused.map(i => esc(i.title || i.source_id)).join(', ')}</div>`;
    // Green only once nothing of the kind waits: no question, no held film, and a test (if any) confirmed.
    const settled = !td && !held.length && (!test || test.canary_state === 'confirmed');
    h += `<div class="st ${settled ? 'done' : 'need'} wrow" data-kind="${esc(k)}"><div class="wh"><span class="sw">${esc(FIXKIND[k] || k)}</span></div>${b}<div class="pkmsg mut small"></div></div>`;
  }
  const dnw = (p.refused || []).filter(x => x.code === 'kind_does_not_work');
  if (dnw.length) h += `<div class="st skip wrow"><div class="wh"><span class="sw">Does not work on this device</span></div><div class="small">${dnw.map(x => esc(x.title || x.source_id)).join(', ')}</div><div class="mut small">Devices → clear it to offer the fix again.</div></div>`;
  return h + `</div>`;
}
// The plan's kind buttons: another test film (POST /plans/{id}/test-item), and the link that opens a
// waiting test's "fix the rest untested" step on its decision page.
function wirePlanKinds(root, p, again) {
  root.querySelectorAll('button[data-swap]').forEach(b => b.onclick = async () => {
    const box = b.closest('[data-kind]'), msg = box.querySelector('.pkmsg');
    b.disabled = true;
    try { await api('/plans/' + encodeURIComponent(p.id) + '/test-item', {method: 'POST', json: {source_id: box.querySelector('select[data-swap-pick]').value}}); again(); }
    catch (e) { b.disabled = false; msg.className = 'pkmsg bad small'; msg.textContent = e.message; }
  });
  root.querySelectorAll('a[data-untested]').forEach(a => a.onclick = e => {
    DSTEP[a.dataset.untested] = 'release_untested';
    if (location.hash === a.getAttribute('href')) { e.preventDefault(); route(); }
  });
  wireUntestedNow(root, again);
}
// #/plans/<id>: one plan, by kind of fix, then its files.
screens.plans = async (v, id) => {
  let p; try { p = await api('/plans/' + encodeURIComponent(id || '-')); }
  catch (e) { v.innerHTML = `<h1>Plan</h1><div class="card banner bad">${esc(e.message)}</div><p><a href="#/activity">Activity →</a></p>`; return; }
  v.innerHTML = `<h1>Plan for ${devName(p.device_id)}</h1>` + kindSections(p) + planCard(p) + `<p class="small"><a href="#/activity?t=plans">Every plan</a></p>`;
  wirePlanKinds(v, p, () => screens.plans(v, p.id));
};
// The plans; kinds (Activity → Plans): each plan in progress also shows its kinds of fix, with
// "Test this film instead" and "Fix the remaining M anyway, untested" where they apply.
function plansHTML(pl, kinds) {
  if (pl === null) return kinds ? '<div class="card mut">This server keeps no plans (it runs without fixes).</div>' : '';
  if (pl instanceof Error) return `<h2>Plans</h2><div class="card bad">${esc(pl.message)}</div>`;
  let h = `<h2>Plans</h2><div class="card wlist">`;
  const kindsOf = p => kinds && planOpen(p) ? kindSections(p, true) : '';
  h += pl.length ? pl.map(p => planRow(p) + (kindsOf(p) ? `<div data-plan="${esc(p.id)}">${kindsOf(p)}</div>` : '')).join('')
    : '<span class="mut small">No plan yet.</span>';
  return h + `</div><div id="plmsg" class="mut small"></div>`;
}
// The plan behind a decision: device, who proposed it, and each file with its class, size,
// what it loses (or what an added audio track adds) and its state. Titles come from the media server: untrusted, so esc().
function planCard(p, here = '') {
  let h = `<h2>The plan</h2><div class="card"><div>${esc((PLANSTATE[p.state] || ['', p.state])[1])} · for ${devName(p.device_id)} · ${p.when === 'now' ? 'asks to run now' : 'runs in your fix hours'}</div>
    <div class="mut small">Proposed by ${byWho(p.created_by || {})} · ${esc(when(p.created_at))}${p.expires_at ? ' · its approval lapses ' + esc(when(p.expires_at)) : ''}</div>`;
  if (p.canary) h += `<div class="small${p.canary.state === 'failed' ? ' warn' : ''}">${esc(canaryWord(p.canary.state, p.canary.by, p, srtCanary(p)))}</div>`;
  if (p.waiting && planOpen(p)) h += waitLine(FIXWAIT[p.waiting.reason] || p.waiting.detail || p.waiting.reason);
  // The plan's open questions, each one click away: the plan page itself has no answer buttons.
  const open = (p.decisions || []).filter(x => x.state === 'open' && x.id !== here);
  if (open.length) h += `<div class="small" style="margin-top:4px">${open.map(x => `<a href="${decisionHref(x.id)}">${esc(dkind(x))} →</a>`).join(' · ')}</div>`;
  h += `<table class="tbl" style="margin-top:8px"><tr><th>File</th><th>Fix</th><th>Size</th><th>State</th></tr>`;
  for (const it of p.items || []) {
    const cls = it.action_class === 'lossy' ? ['warn', 'Lossy'] : it.action_class === 'additive' ? ['ok', 'Adds a track'] : ['ok', 'Lossless'];
    const st = it.result ? (STATE[it.result.state] || ['', it.result.state])[1] : (ITEMSTATE[it.state] || it.state);
    h += `<tr><td data-l="File"><span class="tt">${esc(it.title || it.source_id)}</span>${it.test ? ' <span class="tag">Test film</span>' : ''}</td>
      <td data-l="Fix"><span class="tag ${cls[0]}">${cls[1]}</span> ${esc((FIXNAME[it.remedy] || [it.remedy])[0])}${it.loss ? `<div class="small warn">Loses: ${esc(it.loss)}</div>` : ''}${it.adds ? `<div class="small">Adds: ${esc(it.adds)}</div>` : ''}${it.alternative ? `<div class="mut small">Instead: ${routeHTML(null, it.alternative)}</div>` : ''}</td>
      <td data-l="Size" class="mono">${gb(it.size)}${!it.result || it.result.state === 'queued' ? estimateLine(it.estimate) : ''}</td><td data-l="State">${esc(st)}${it.reason ? `<div class="mut small">${esc(it.reason)}</div>` : ''}</td></tr>`;
  }
  h += `</table>`;
  if ((p.refused || []).length) h += `<div class="mut small" style="margin-top:6px">Left out: ${p.refused.map(x => esc(x.title || x.source_id) + ' (' + esc(x.reason) + ')').join('; ')}</div>`;
  return h + `</div>`;
}
// The decision page's state across its redraw: the last answer's result, and a pending undo confirmation.
let DMSG = null; // {id, cls, text, link}
const DUNDO = {}; // decision id -> {days, auto, orig, done}
const undoAsk = async fx => Object.assign({fx, orig: undoOrig(fx), done: undoOrig(fx, true)}, fx ? await retentionDays(fx) : {days: -1});
function decisionButtons(d, answers = d.resolutions || [], p = null, fx = null) {
  // Only the owner answers here (the resolve route is the owner's); an agent approves loss through its own
  // tool (approve_lossy), under the owner's switch.
  const rs = answers.filter(() => S.me.role === 'owner');
  if (!rs.length) return `<div class="mut small" style="margin-top:8px">Answering it needs an owner token.</div>`;
  const uw = undoWords(fx);
  if (DUNDO[d.id] && offered(d, p, 'undo', fx)) return `<div class="card banner small" style="margin-top:8px">${uw.ask} ${uw.what} is hidden from the library at once
    (the media server drops it at its next library scan) and ${esc(purgeWords(DUNDO[d.id].days, DUNDO[d.id].auto))}. ${esc(DUNDO[d.id].orig)}
    <div class="row" style="margin-top:6px"><button data-dres="undo" data-sure="1">${uw.yes}</button><button class="ghost" data-dundo-no="1">Not now</button></div></div>`;
  if (DSTEP[d.id]) return stepHTML(d, p, DSTEP[d.id]);
  return (d.kind === 'release' ? lossyBoxes(p, kindOf(d, p)) : '') + `<div class="row${d.kind === 'canary' ? ' pair' : ''}" style="margin-top:10px">` +
    rs.filter(r => offered(d, p, r, fx)).map(r => `<button ${r === DPRIMARY[d.kind] ? '' : 'class="outline strong" '}data-dres="${esc(r)}">${esc(r === 'release_untested' ? untestedWord(heldOf(p, kindOf(d, p)).length) : resWord(d, r, fx))}</button>`).join('') + `</div>`;
}
async function decisionList(v) {
  const ds = await openDecisions();
  let h = '<h1>Needs you</h1>';
  if (ds === null) h += '<div class="card mut">This server keeps no decisions (it runs without fixes), or it does not answer.</div>';
  else if (!ds.length) h += '<div class="card mut">Nothing waits for you.</div>';
  else h += '<div class="card wlist">' + ds.map(d => `<div class="st need wrow"><div class="wh"><span class="sw">Needs you</span><a class="tt" href="${decisionHref(d.id)}">${esc(dkind(d))}</a><span class="wm">${esc(when(d.created_at))}</span></div><div class="mut small">${esc(d.note || '')}</div></div>`).join('') + '</div>';
  v.innerHTML = h;
}
// #/decisions/<id>: one decision with the plan behind it and its answers.
screens.decisions = async (v, id) => {
  if (!id) return decisionList(v);
  if (!v.querySelector('#dbody')) v.innerHTML = '<div id="dbody" class="card mut">Loading…</div>';
  let d; try { d = await api('/decisions/' + encodeURIComponent(id)); }
  catch (e) { v.innerHTML = `<h1>Decision</h1><div class="card banner bad">${esc(e.message)}</div><p><a href="#/decisions">Everything that needs you →</a></p>`; return; }
  const p = d.plan || null, open = d.state === 'open';
  let fx = null;
  if (d.fix_id) { try { fx = ((await api('/fixes')).fixes || []).find(x => x.id === d.fix_id) || null; } catch (e) {} }
  let h = `<h1>${esc(dkind(d))}</h1><p class="sub">${esc(d.note || '')}</p><div id="dbody" class="card">`;
  h += `<div class="mut small">Asked ${esc(when(d.created_at))}${p ? ' · plan for ' + devName(p.device_id) : d.device_id ? ' · for ' + devName(d.device_id) : ''}</div>`;
  if (fx) h += `<div style="margin-top:6px">File: <b>${esc(fx.title || fx.source_id)}</b></div><div class="path">${esc((fx.result && fx.result.sibling) || fx.server_path || '')}</div>`;
  if (d.seen && d.seen.words) h += `<div class="small" id="dseen" style="margin-top:6px"><b>What the server saw:</b> ${esc(d.seen.words)}${d.seen.summary === 'nothing' ? '' : ' <span class="mut">It only informs your answer; it never answers for you.</span>'}</div>`;
  if ((d.evidence || []).length) h += `<div class="small" style="margin-top:6px">Seen meanwhile:<ul style="margin:4px 0 0 18px;padding:0">${d.evidence.map(x => `<li>${esc(x)}</li>`).join('')}</ul></div>`;
  if (!open) h += `<div class="ok" style="margin-top:6px">Answered: ${esc(resWord(d, d.resolution, fx))}${d.resolved_by ? ' — ' + byWho(d.resolved_by) : ''} · ${esc(when(d.resolved_at))}${d.resolution_note ? '<div class="mut small">' + esc(d.resolution_note) + '</div>' : ''}</div>`;
  if (open && d.kind === 'regression' && fx) h += `<div class="small" style="margin-top:6px">${esc(undoQ(fx, srtOf(d, fx)).trim())}</div>`;
  h += decisionDetail(d, p);
  if (DMSG && DMSG.id === d.id) h += `<div class="small ${DMSG.cls}" style="margin-top:6px">${answerMsg(DMSG)}</div>`;
  if (open) h += `<div data-did="${esc(d.id)}">${decisionButtons(d, d.resolutions || [], p, fx)}</div>`;
  h += `</div>`;
  if (p) h += fold('plan', 'The plan', kindSections(p) + planCard(p, d.id) + `<p class="small"><a href="${planHref(p.id)}">The whole plan →</a></p>`);
  h += `<p class="small"><a href="#/decisions">Everything that needs you →</a> · <a href="#/activity">Activity</a></p>`;
  const was = openFolds(v);
  v.innerHTML = h;
  reopenFolds(v, was);
  const again = () => screens.decisions(v, d.id);
  if (p) wirePlanKinds(v, p, again);
  v.querySelectorAll('button[data-dres]').forEach(b => b.onclick = async () => {
    const r = b.dataset.dres;
    if (r === 'undo' && !b.dataset.sure) { b.disabled = true; DUNDO[d.id] = await undoAsk(fx); again(); return; }
    if (firstStep(d, r, b)) { again(); return; }
    const extra = answerExtra(b.closest('[data-did]'), r);
    v.querySelectorAll('button[data-dres]').forEach(x => x.disabled = true);
    DMSG = Object.assign({id: d.id}, await answerDecision(d, r, p, extra));
    delete DSTEP[d.id];
    delete DUNDO[d.id];
    again();
  });
  const no = v.querySelector('button[data-dundo-no]'); if (no) no.onclick = () => { delete DUNDO[d.id]; again(); };
  const sno = v.querySelector('button[data-dstep-no]'); if (sno) sno.onclick = () => { delete DSTEP[d.id]; again(); };
};

// The retention purge in Settings → Cleanup (GET /purge, POST /purge/runs): one line, the
// list of hidden names the service left behind with their states and reasons, and a
// person's button behind a confirm row naming the count and size. Nothing runs it on
// its own (only where a library has the consent). PURGE keeps the step across the redraw: {step: ask|busy|done|bad, text, n, size}.
const PURGE = {};
const PKIND = {undone_copy: 'Undone copy', undone_copy_link_only: 'Undone copy (library without no-replace rename)',
  second_name: 'Second name of an undone copy', undone_replace: 'Converted file of an undone replace', held_original: 'Original held by a replace',
  released_original: 'Original you asked to delete',
  live_second_name: 'Second name of a copy in use', kept_copy: 'Copy kept after a failed publish'};
const PSTATE = {eligible: ['warn', 'Eligible now'], waiting: ['', 'Waiting'], needs_person: ['bad', 'Needs you'], kept: ['mut', 'Never purged'], gone: ['mut', 'Gone']};
// What a run would delete: each eligible name; the size counts each copy once (a second name frees nothing);
// orig counts the originals among them: ones a person asked to delete, and replaced ones whose keep time is up.
const purgeEligible = items => {
  const e = (items || []).filter(x => x.state === 'eligible');
  return {n: e.length, size: e.filter(x => x.kind !== 'second_name').reduce((s, x) => s + (x.size || 0), 0),
    orig: e.filter(x => x.kind === 'released_original' || x.kind === 'held_original').length};
};
// Files changed on a pool's disk that the pool still serves the old way (worker.pool_visibility).
function poolPendingLine(wk) {
  const v = wk.pool_visibility;
  return v ? `<div class="mut small">${plural(v.pending, 'file')} changed on the pool's disk, not yet seen through the pool, the oldest since ${esc(when(v.oldest_since))}. The originals are held until it is seen; a program that keeps the old file open delays it.</div>` : '';
}
// A replace or undo on a pool's disk that the pool was not seen to serve yet: a player may still get the old file.
const poolPendingHTML = x => x.pool_pending_since ? `<div class="small warn">The pool still showed the old file when last checked (changed ${esc(when(x.pool_pending_since))}): a player may still get it. A program that keeps it open, often a paused player, delays this; nothing is lost.</div>` : '';
// Where a job on a mergerfs pool's disk put a name: the library's name of it and the disk (the purge list and the journal).
const poolPlace = x => x.disk ? `<div class="mut small">${esc(x.pool_name || x.pool_path || '')} on the pool's disk ${esc(x.disk)}</div>` : '';
const PTH = '<tr><th>Hidden name</th><th>State</th><th>Why</th></tr>';
// Originals a replace holds (PurgeItem held): their own group, because the automatic purge of them is a
// rule set of its own. Per film: why it is kept (the first rule that holds it), what else is missing, and
// what a person can do. HELDUI keeps a dismissal's step across the redraw, by fix and complaint id:
// {step: ask|busy|done|bad, text}; a finished one is told under its film, by fix id.
const HELDUI = {};
const HELDACT = {wait: 'Nothing to do now: the service looks again by itself.', test_kind: 'Test this kind of fix on its device and answer how it played.',
  play_copy: 'Play the film from the beginning on its device (not resumed) for a minute or two, after the media server has scanned the library.',
  dismiss_complaint: 'If the complaint no longer stands, dismiss it below.', look_at_file: 'Look at the files in the film\'s folder; the service does not decide this one.'};
// Advice for one action; a play is noted only while playback is watched, so with that off the advice says so.
const heldAct = a => a === 'play_copy' && (((S.settings || {}).installation || []).find(x => x.env === 'PLAYDOCARR_WATCH_PLAYBACK') || {}).value === 'off'
  ? 'This copy has not been seen playing on its device, and playback watching is off (PLAYDOCARR_WATCH_PLAYBACK): turn it on first, or a play is not noted.' : HELDACT[a] || a;
const complaintWhere = c => `${c.device || c.device_id || 'a device not recorded'}, ${c.at ? when(c.at) : 'on a day not recorded'}`;
function complaintHTML(x, c, can) {
  const key = x.fix_id + '/' + c.id, u = HELDUI[key] || {}, owner = S.me.role === 'owner';
  const ids = `data-hc-fix="${esc(x.fix_id)}" data-hc-id="${esc(c.id)}"`;
  let h = `<div class="small" style="margin-top:6px">“Something was wrong”: ${esc(complaintWhere(c))}</div>`;
  if (!can) return h; // an original kept for good: a dismissal would change nothing
  if (u.step === 'bad') h += `<div class="small bad">Not dismissed: ${esc(u.text)}</div>`;
  if (u.step === 'ask' || u.step === 'busy') {
    const dis = u.step === 'busy' ? 'disabled' : '';
    return h + `<div class="card banner small" style="margin-top:6px">Dismiss the complaint about this copy on <b>${esc(complaintWhere(c))}</b>?
      No file is deleted by this, and it is not “played right”: it only takes this one complaint off the original. The other reasons to keep the original stay. A dismissed complaint is not opened again.
      <div class="row" style="margin-top:6px"><button data-hc="yes" ${ids} ${dis}>${dis ? 'Dismissing…' : 'Yes, dismiss it'}</button>
      <button class="ghost" data-hc="no" ${ids} ${dis}>Keep it open</button></div></div>`;
  }
  return h + `<div class="row" style="margin-top:4px"><button class="small ghost" data-hc="ask" ${ids} ${owner ? '' : 'disabled'}>Dismiss this complaint</button>${disabledHint(owner ? '' : 'Only the owner in person dismisses a complaint.')}</div>`;
}
function heldHTML(items) {
  if (!items.length) return '';
  const on = items.some(x => ((x.held || {}).checks || []).some(k => k.rule === 'switch' && k.ok));
  let h = `<h3>Originals held by a replace</h3><div class="card">${on ? '' : '<div>The automatic purge of held originals is off in this version: the service deletes none of these by itself.</div>'}
    <table class="tbl"><tr><th>Held original</th><th>State</th><th>Why it is kept</th></tr>`;
  for (const x of items) {
    const v = x.held || {}, s = x.state === 'kept' ? ['mut', 'Kept'] : PSTATE[x.state] || ['', x.state], acts = v.actions || [], done = HELDUI[x.fix_id] || {};
    // The reason already tells the first rule that holds it, and the line above the switch.
    const missing = [...new Set((v.checks || []).filter(k => !k.ok && k.rule !== 'switch' && !(x.reason || '').includes(k.why)).map(k => k.why))];
    h += `<tr><td data-l="Held original"><span class="tt">${esc((x.name || '').split('/').pop() || x.job_id)}</span>${x.size ? `<div class="mut small">${gb(x.size)}</div>` : ''}${poolPlace(x)}</td>
      <td data-l="State" class="${s[0]}">${s[1]}${x.state === 'waiting' && x.eligible_at ? `<div class="mut small">from ${esc(when(x.eligible_at))}</div>` : ''}</td>
      <td data-l="Why it is kept" class="small">${esc(cap1(x.reason))}` +
      (missing.length ? `<div style="margin-top:6px">Also missing:</div><ul class="plain">${missing.map(w => `<li>${esc(cap1(w))}</li>`).join('')}</ul>` : '') +
      (acts.length ? `<div style="margin-top:6px">What you can do:</div><ul class="plain">${acts.map(a => `<li>${esc(heldAct(a))}</li>`).join('')}</ul>` : '') +
      (v.complaints || []).map(c => complaintHTML(x, c, acts.includes('dismiss_complaint'))).join('') +
      (done.step === 'done' ? `<div class="small ok" style="margin-top:6px">${esc(done.text)}</div>` : '') + `</td></tr>`;
  }
  return h + `</table></div>`;
}
function wireHeld(again) {
  document.querySelectorAll('button[data-hc]').forEach(b => b.onclick = async () => {
    const fix = b.dataset.hcFix, id = b.dataset.hcId, key = fix + '/' + id;
    if (b.dataset.hc === 'ask') { delete HELDUI[fix]; HELDUI[key] = {step: 'ask'}; again(); return; }
    if (b.dataset.hc === 'no') { delete HELDUI[key]; again(); return; }
    HELDUI[key] = {step: 'busy'}; b.disabled = true; b.textContent = 'Dismissing…';
    try {
      await api('/fixes/' + encodeURIComponent(fix) + '/complaints/' + encodeURIComponent(id) + '/dismiss', {method: 'POST', json: {}});
      delete HELDUI[key];
      HELDUI[fix] = {step: 'done', text: 'Complaint dismissed. Nothing was deleted.'};
    } catch (e) { HELDUI[key] = {step: 'bad', text: e.message}; }
    again();
  });
}
async function purgeHTML() {
  let p; try { p = await api('/purge'); } catch (e) { return e.code === 'fixes_unavailable' ? '' : `<h3>Retention purge</h3><div class="card bad">${esc(e.message)}</div>`; }
  const items = p.items || [], el = purgeEligible(items), u = PURGE;
  // A confirmation names one list; when the list on screen changes, ask again on the new one.
  if ((u.step === 'ask') && u.plan !== (p.plan_hash || '')) Object.assign(u, {step: 'bad', refused: true, text: 'The list changed while you were deciding; look at it again.'});
  // Held originals are a group of their own below, neither counted nor listed among the hidden copies.
  const heldItems = items.filter(x => x.kind === 'held_original'), rest = items.filter(x => x.kind !== 'held_original');
  const copies = rest.filter(x => x.state !== 'gone' && x.kind !== 'second_name').length;
  const lr = p.last_run;
  const last = lr ? `last run ${esc(when(lr.at))}${lr.who === 'automatic' ? ' (automatic, by your consent)' : ''}: ${plural(lr.removed, 'name')} deleted, ${gb(lr.freed_bytes)} freed${lr.conflict ? ', stopped at a conflict' : ''}` : 'never run';
  // What the hidden names hold in all (GET /purge totals): undone copies, eligible and waiting alike, and held originals.
  const tot = p.totals || {}, hu = tot.hidden_undone || {}, ho = tot.held_originals || {};
  const held = hu.count || ho.count ? `<div class="small">On disk under hidden names: ${plural(hu.count || 0, 'undone copy', 'undone copies')}, <span class="num">${gb(hu.bytes)}</span> (eligible and waiting)${ho.count ? `; ${plural(ho.count, 'held original')}, <span class="num">${gb(ho.bytes)}</span>` : ''}.</div>` : '';
  let h = `<h3>Retention purge</h3><div class="card"><div>Retention purge: ${plural(copies, 'hidden copy', 'hidden copies')}, ${gb(el.size)} eligible; ${last}.</div>${held}
    <div class="mut small">Hidden copies go only after each library's undo time. An agent cannot start this. An original is deleted only when you ask${heldPurgeOn() ? ', or when its undo time is up' : ''}.</div>`;
  if (!p.on) h += `<div>${offLine('Retention purge', p.off_reasons, FOFF, 'h-fixes')}</div>`;
  if (u.step === 'done') h += `<div class="small ${u.bad ? 'warn' : 'ok'}" style="margin-top:6px">${esc(u.text)}</div>`;
  if (u.step === 'bad') h += `<div class="small bad" style="margin-top:6px">${u.refused ? 'Nothing deleted: ' : 'The run failed: '}${esc(u.text)}</div>`;
  if (u.step === 'ask' || u.step === 'busy') {
    h += `<div class="card banner small" style="margin-top:6px">Delete ${plural(u.n, 'hidden name')} (${gb(u.size)}) now? ${u.orig ? `${plural(u.orig, 'is an original', 'are originals')} (one you asked to delete, or a replaced one whose keep time is up): a deleted original cannot come back. Any other belongs` : 'They belong'} to copies you undid at least the retention days ago;
      each is checked against the journal right before it goes, and the run stops at the first one that does not match. It waits if something plays. This cannot be undone.${u.orig ? '' : ' The originals are untouched.'}
      <div class="row" style="margin-top:6px"><button id="pgYes" ${u.step === 'busy' ? 'disabled' : ''}>${u.step === 'busy' ? 'Deleting…' : 'Yes, delete ' + plural(u.n, 'name')}</button>
      <button class="ghost" id="pgNo" ${u.step === 'busy' ? 'disabled' : ''}>Keep them</button></div></div>`;
  } else if (p.on && el.n) {
    const pOff = S.me.role === 'owner' ? '' : 'Only the owner in person starts a purge.';
    h += `<div class="row" style="margin-top:10px"><button id="pgRun" class="ghost" ${pOff ? 'disabled' : ''} data-n="${el.n}" data-size="${el.size}" data-orig="${el.orig}" data-plan="${esc(p.plan_hash || '')}">Delete ${el.orig ? 'what is eligible' : 'the eligible copies'} now</button>${disabledHint(pOff)}</div>`;
  }
  h += `</div>`;
  if (rest.length) {
    h += `<div class="card"><table class="tbl">${PTH}`;
    for (const x of rest) {
      const s = PSTATE[x.state] || ['', x.state];
      h += `<tr><td data-l="Hidden name"><span class="tt">${esc((x.name || '').split('/').pop() || x.job_id)}</span><div class="mut small">${esc(PKIND[x.kind] || x.kind)}${x.size ? ' · ' + gb(x.size) : ''}</div>${poolPlace(x)}</td>
        <td data-l="State" class="${s[0]}">${s[1]}${x.state === 'waiting' && x.eligible_at ? `<div class="mut small">from ${esc(when(x.eligible_at))}</div>` : ''}</td>
        <td data-l="Why" class="small">${esc(x.reason || '')}</td></tr>`;
    }
    h += `</table></div>`;
  }
  return h + heldHTML(heldItems);
}
function wirePurge(again) {
  wireHeld(again);
  const run = $('#pgRun'), yes = $('#pgYes'), no = $('#pgNo');
  if (run) run.onclick = () => { Object.keys(PURGE).forEach(k => delete PURGE[k]); Object.assign(PURGE, {step: 'ask', n: +run.dataset.n, size: +run.dataset.size, orig: +run.dataset.orig, plan: run.dataset.plan}); again(); };
  if (no) no.onclick = () => { Object.keys(PURGE).forEach(k => delete PURGE[k]); again(); };
  if (yes) yes.onclick = async () => {
    PURGE.step = 'busy'; yes.disabled = true; yes.textContent = 'Deleting…';
    try {
      // The run acts only on the list shown when the person asked (plan_hash); a changed list is refused.
      const d = await api('/purge/runs', {method: 'POST', json: {dry_run: false, plan_hash: PURGE.plan || ''}}), r = d.run || {};
      const text = `Deleted ${plural(r.removed || 0, 'hidden name')}, ${gb(r.freed_bytes)} freed.` +
        (r.conflict ? ' The run stopped at a name that no longer matched the journal; that name was not deleted — see its row below.' : '') +
        (r.stopped && !r.conflict ? ' Stopped: ' + r.stopped : '');
      Object.assign(PURGE, {step: 'done', text, bad: !!(r.conflict || r.stopped)});
    } catch (e) {
      // A refusal (4xx) deleted nothing; a failure part way may have deleted some names first.
      const refused = e.status >= 400 && e.status < 500;
      Object.assign(PURGE, {step: 'bad', refused, text: e.message + (e.code === 'waiting_idle' ? ' Try again when nothing plays.' : e.code === 'busy' ? ' Another run is in progress.' : e.code === 'plan_changed' ? ' The list changed since it was shown; look at it again.'
        : refused ? '' : ' Names deleted before it stopped are no longer listed as eligible; the journal (playdocarr journal) records each one.')});
    }
    again();
  };
}

// "Delete original" for films kept as both (GET /originals, POST /fixes/{id}/delete-original,
// POST /originals), the owner's: on a finished fix's row, and for every eligible film at once on
// the Activity screen. One confirm that says it cannot be undone; the request carries the token of
// what the person saw, and a changed film or list is refused. While the replace gate is shut no
// button shows and the card says it is not offered in this version. ORIGUI keeps each step
// across the redraw, by fix id or 'all': {step: ask|busy|done|bad, text, token, bad}.
const ORIGUI = {};
// What a finished copy's row says: next to its original, or in its place.
const doneWords = x => {
  if (isSrt(x)) return '<span class="ok">Subtitles added beside the film</span>'; // never a replace
  const r = x.result || {}, d = x.delete_original;
  if (!r.replaced) return origAway(x) ? '<span class="warn">Copy added; its original may have moved</span>' : '<span class="ok">Copy added next to the original</span>';
  if (exchangeStopped(x) || origAway(x)) return `<span class="warn">The copy has the original's name, but the replace did not end cleanly</span>`;
  return `<span class="ok">The copy took the original's name</span>` + (d && r.held_original
    ? `<div class="mut small">You asked ${esc(when(d.at))} to delete the original; it is deleted while nothing plays (Settings → Cleanup lists it until then).</div>` : '');
};
// An exchange with the original (a delete of it, a replace after seeding) that was refused or ended
// in conflict keeps its reason; the result says where the original is when that is not the film's name.
const exchangeStopped = x => !!((x.delete_original || {}).stopped || (x.later_replace || {}).stopped);
const origAway = x => !!(x.result && (x.result.original_at || x.result.original_unsure));
const origWhere = r => !r.original_unsure ? `The original is at ${r.original_at}.`
  : r.original_at ? `Where the original is was not confirmed; it may be at ${r.original_at}.`
  : 'The original was not found at any name of the replace, so where it is now is not known.';
// Both, on every done fix's row, whether or not the copy ended under the film's name; and, while a
// person's delete of the original is not finished, what it waits for (its note).
function stoppedHTML(x) {
  const r = x.result || {}, d = x.delete_original || {}, later = (x.later_replace || {}).stopped;
  return (d.stopped || d.note ? `<div class="small warn">${esc(cap1(d.stopped || d.note))}.</div>` : '') + // a stop begins "the original was not deleted"
    (later ? `<div class="${r.replaced || origAway(x) ? 'warn' : 'mut'} small" style="margin-top:6px">Replacing the original: stopped — ${esc(later)}.</div>` : '') +
    (origAway(x) ? `<div class="small warn">${esc(origWhere(r))}</div>` : '') +
    (x.placement_note ? `<div class="mut small">${esc(cap1(x.placement_note))}.</div>` : '') + // set to replace, copied beside instead
    (r.disk ? `<div class="mut small">On the pool's disk ${esc(r.disk)}.</div>` : '') + poolPendingHTML(x) +
    (r.replaced && r.held_original ? `<div class="mut small">The original is kept aside for undo. <a href="#/settings?a=s-cleanup">Why it is kept, and until when →</a></div>` : '') +
    ((x.complaints || []).some(c => !c.closed) ? `<div class="small warn">“Something was wrong” was said of this copy and is still open. <a href="#/settings?a=s-cleanup">See it under Cleanup →</a></div>` : '');
}
const origRunText = r => {
  const films = r.films || [], held = films.filter(f => f.outcome === 'held').length;
  return `Deleted ${plural(r.removed || 0, 'original')}, ${gb(r.freed_bytes)} freed.` +
    (held ? ` ${plural(held, 'original')} still held: the copy took its name, and the original is deleted at the next quiet moment.` : '') +
    (r.stopped ? ' Stopped: ' + r.stopped : '');
};
function origHTML(x) {
  const u = ORIGUI[x.id] || {}, k = origOf(x.id);
  if (u.step === 'done') return `<div class="small ${u.bad ? 'warn' : 'ok'}">${esc(u.text)}</div>`;
  const bad = u.step === 'bad' ? `<div class="small bad">Not deleted: ${esc(u.text)}</div>` : '';
  if (!k) return bad;
  if (u.step === 'ask' || u.step === 'busy') {
    const dis = u.step === 'busy' ? 'disabled' : '';
    return `<div class="card banner small" style="margin-top:6px">Delete the original of <b>${esc(x.title || x.source_id)}</b> (frees ${gb(k.frees_bytes)})?
      The checked copy takes the original's name, so the media server keeps one version, and the original is deleted. This cannot be undone. It waits if something plays.
      <div class="row" style="margin-top:6px"><button data-orig-yes="${esc(x.id)}" ${dis}>${dis ? 'Deleting…' : 'Yes, delete the original'}</button>
      <button class="ghost" data-orig-no="${esc(x.id)}" ${dis}>Keep both</button></div></div>`;
  }
  return bad + `<div style="margin-top:6px"><button class="ghost" data-orig="${esc(x.id)}">Delete original (frees ${gb(k.frees_bytes)})</button></div>`;
}
function originalsHTML() {
  const o = ORIGS;
  if (!o) return '';
  let h = `<h2>Originals of fixed films</h2><div class="card">`;
  if (o.closed) return h + `<div>Deleting originals is not offered in this version.</div><div class="mut small">${esc(o.message || '')}</div></div>`;
  const items = o.items || [], waiting = o.waiting || [], u = ORIGUI.all || {};
  if (u.step === 'ask' && u.token !== (o.list_token || '')) Object.assign(u, {step: 'bad', text: 'The list changed while you were deciding; look at it again.'});
  h += `<div>${plural(items.length + waiting.length, 'film')} kept as both (a checked copy next to its original); ${plural(items.length, 'original')} can be deleted now (frees ${gb(o.frees_bytes)}).</div>`;
  if (u.step === 'done') h += `<div class="small ${u.bad ? 'warn' : 'ok'}" style="margin-top:6px">${esc(u.text)}</div>`;
  if (u.step === 'bad') h += `<div class="small bad" style="margin-top:6px">Nothing deleted: ${esc(u.text)}</div>`;
  if (u.step === 'ask' || u.step === 'busy') {
    const dis = u.step === 'busy' ? 'disabled' : '';
    h += `<div class="card banner small" style="margin-top:6px">Delete the originals of ${plural(items.length, 'fixed film')} (frees ${gb(o.frees_bytes)})?
      Each checked copy takes its original's name and the original is deleted. This cannot be undone. At most ${o.max_per_request || 20} at a time; it waits if something plays.
      <div class="row" style="margin-top:6px"><button id="orYes" ${dis}>${dis ? 'Deleting…' : 'Yes, delete ' + plural(items.length, 'original')}</button>
      <button class="ghost" id="orNo" ${dis}>Keep both</button></div></div>`;
  } else if (items.length) {
    h += `<div class="row" style="margin-top:10px"><button id="orAll" class="ghost" data-token="${esc(o.list_token || '')}">Delete originals of all fixed films (frees ${gb(o.frees_bytes)})</button></div>`;
  }
  if (waiting.length) h += `<div class="mut small" style="margin-top:6px">Not now: ${waiting.map(k => `${esc(k.title || k.fix_id)} — ${esc(k.reason || '')}${heldByHTML(k)}`).join('; ')}.</div>`;
  return h + `</div>`;
}
// Which signal held an original while seeding (seeding decision 2026-12-09), from an originals item
// (hold_source, torrent, seeding_notes) or a later replace's seeding answer (source, torrent, notes).
const HELDBY = {
  qbittorrent: t => 'qBittorrent: still seeding as ' + t,
  qbittorrent_hint: t => 'may still be seeding: qBittorrent has a file of the same name and size' + (t ? ' (' + t + ')' : ''),
  links: () => 'another link to this file exists',
};
function heldByHTML(k) {
  const src = k.hold_source || '', notes = k.seeding_notes || [];
  // The reason already names qBittorrent's answer; the tag says which signal it was.
  const by = HELDBY[src] ? ` <span class="tag">${esc(src === 'links' ? HELDBY.links() : src === 'qbittorrent_hint' ? 'held by qBittorrent: same name and size' : 'held by qBittorrent')}</span>` : '';
  return by + (notes.length ? ` <span class="warn">(${esc(notes.join('; '))})</span>` : '');
}
// A copy beside its original that replaces it once seeding ends (wait for one link): what the latest
// scan found and which signal said so.
function laterHTML(x) {
  const lr = x.later_replace;
  if (!lr || lr.stopped || x.state !== 'done' || (x.result && x.result.replaced)) return ''; // a stopped one: stoppedHTML
  const s = lr.seeding || {};
  return `<div class="mut small" style="margin-top:6px">Replaces the original once seeding ends${lr.note ? ': ' + esc(lr.note) : ''}.` +
    heldByHTML({hold_source: s.state === 'seeding' ? s.source : '', seeding_notes: s.notes}) + `</div>`;
}
// The latest Radarr or Sonarr rescan after the fix, a later replace or an undo: a mismatch (another file,
// or the right one still described as the old one) is a warning whose note says what differs and what to
// do there (nothing was done about it), a failure a quiet line with its code.
const RESCANAFTER = {fix: 'after the fix', replace: 'after the copy took the original\'s place', undo: 'after the undo'};
function arrRescanHTML(x) {
  const a = x.arr_rescan;
  if (!a) return '';
  const when = RESCANAFTER[a.event] || '';
  if (a.state === 'mismatch') return `<div class="warn small" style="margin-top:6px">Check ${a.kind === 'sonarr' ? 'Sonarr' : 'Radarr'} (${esc(when)}): ${esc(a.note || a.code || '')}.</div>`;
  return `<div class="mut small" style="margin-top:6px">${esc(a.note || a.state)} (${esc(when)}).</div>`;
}
function wireOriginals(again) {
  const refused = e => e.message + (e.code === 'waiting_idle' ? ' Try again when nothing plays.' : e.code === 'busy' ? ' A purge is in progress; try again when it ends.' : '');
  document.querySelectorAll('button[data-orig]').forEach(b => b.onclick = () => {
    const k = origOf(b.dataset.orig); if (!k) return;
    ORIGUI[k.fix_id] = {step: 'ask', token: k.confirm_token}; again();
  });
  document.querySelectorAll('button[data-orig-no]').forEach(b => b.onclick = () => { delete ORIGUI[b.dataset.origNo]; again(); });
  document.querySelectorAll('button[data-orig-yes]').forEach(b => b.onclick = async () => {
    const id = b.dataset.origYes, u = ORIGUI[id] || {};
    ORIGUI[id] = Object.assign(u, {step: 'busy'}); b.disabled = true; b.textContent = 'Deleting…';
    try {
      // The request names the film as the person saw it (its confirm token); a changed film is refused.
      const r = (await api('/fixes/' + encodeURIComponent(id) + '/delete-original', {method: 'POST', json: {confirm_token: u.token || ''}})).run || {};
      ORIGUI[id] = {step: 'done', text: origRunText(r), bad: !!r.stopped};
    } catch (e) { ORIGUI[id] = {step: 'bad', text: refused(e)}; }
    await loadOriginals(); again();
  });
  const all = $('#orAll'), yes = $('#orYes'), no = $('#orNo');
  if (all) all.onclick = () => { ORIGUI.all = {step: 'ask', token: all.dataset.token}; again(); };
  if (no) no.onclick = () => { delete ORIGUI.all; again(); };
  if (yes) yes.onclick = async () => {
    const u = ORIGUI.all || {};
    ORIGUI.all = Object.assign(u, {step: 'busy'}); yes.disabled = true; yes.textContent = 'Deleting…';
    try {
      const r = (await api('/originals', {method: 'POST', json: {list_token: u.token || ''}})).run || {};
      ORIGUI.all = {step: 'done', text: origRunText(r), bad: !!r.stopped};
    } catch (e) { ORIGUI.all = {step: 'bad', text: refused(e)}; }
    await loadOriginals(); again();
  };
}

// ---- Devices ----------------------------------------------------------------------
const METHOD = {DirectPlay: ['ok', 'direct play'], DirectStream: ['warn', 'direct stream (repackaged)'], Transcode: ['bad', 'transcode']};
const OPENS = {in_app: 'in this app', other_app: 'in another app', varies: 'it varies', unknown: "don't know"};
const SYMPTOM = {stutter: 'Stutters or judders', black_screen: 'Black screen', no_sound: 'No sound', wrong_colours: 'Wrong colours', other: 'Something else'};
// Named devices held by the server. DEVUI keeps which row is being edited and
// which delete waits for its second click, across redraws.
const DEVUI = {edit: '', del: ''};
const DEVNAME_MAX = 60;
// A name the server accepts (letters, digits, space and - _ . ' ( ), also ’ – —);
// anything else becomes a space, as the server's own seeding does.
const fitDevName = s => Array.from(String(s || '').replace(/[^\p{L}\p{Nd}\p{Mn} \-_.'()’–—]/gu, ' ').replace(/\s+/g, ' ').trim()).slice(0, DEVNAME_MAX).join('').trim();
const uniqueDevName = base => {
  const taken = new Set(S.devices.map(d => d.name.toLowerCase()));
  if (!taken.has(base.toLowerCase())) return base;
  for (let n = 2; ; n++) {
    const sfx = ` (${n})`, name = Array.from(base).slice(0, DEVNAME_MAX - sfx.length).join('').trim() + sfx;
    if (!taken.has(name.toLowerCase())) return name;
  }
};
const deviceOf = playerID => S.devices.find(d => (d.player_ids || []).includes(playerID));
// Players the media server knows from its own device list (Jellyfin, Emby) that this service has not seen
// playing (GET /players/known). Nothing is kept about one until it is bound to a device. A server with no
// such list (Plex), or one that does not answer, gives none.
const KNOWN_WORDS = 'Known to your server, not seen playing by this service yet';
async function loadKnown() { try { S.known = (await api('/players/known')).players || []; } catch (e) { S.known = []; } }
const unboundKnown = () => (S.known || []).filter(k => !deviceOf(k.id));
// A media server keeps every app that ever signed in. The ones active in the last KNOWN_DAYS come first,
// newest first, one row for the same device and app; the rest (older, undated, an earlier version) are
// never dropped, only behind "Show older devices". With nothing recent, all are shown at once.
const KNOWN_DAYS = 30;
function splitKnown(list, now = Date.now()) {
  const at = k => Date.parse(k.last_activity || '') || 0, recent = [], older = [], seen = new Set();
  for (const k of [...list].sort((a, b) => at(b) - at(a))) {
    const same = (k.device || '') + '\n' + (k.client || '');
    if (now - at(k) <= KNOWN_DAYS * 864e5 && !seen.has(same)) { seen.add(same); recent.push(k); } else older.push(k);
  }
  return recent.length ? {recent, older} : {recent: older, older: []};
}
const knownWords = k => `${esc(k.device || 'unnamed device')} <span class="mut">${esc(k.client)}${k.client_version ? ' ' + esc(k.client_version) : ''} — known to your server, not seen playing yet</span>`;
const playerWords = b => {
  if (b.last_seen) return `${esc(b.device || 'unnamed device')} <span class="mut">${esc(b.client)}${b.client_version ? ' ' + esc(b.client_version) : ''}</span>`;
  const k = b.known_to_server ? b : (S.known || []).find(x => x.id === b.id);
  return k ? knownWords(k) : `<span class="mut">a player not seen any more</span>`;
};
const profileOptions = sel => offeredProfiles(sel).map(q => `<option value="${esc(q.id)}" ${q.id === sel ? 'selected' : ''}>${esc(q.name)}</option>`).join('');
function devicesHTML(players) {
  const edit = canEditDevices();
  if (!S.devicesKept) return '<span class="mut">This server keeps no devices, so the page uses the profile of a player you confirmed, or the first profile.</span>';
  let h = '';
  if (!S.devices.length) h += `<div class="mut" style="margin-top:8px">None yet.${edit ? ' Add the device you watch on.' : ' An owner token can add one.'}</div>`;
  for (const d of S.devices) {
    if (edit && DEVUI.edit === d.id) { h += deviceForm(d, players); continue; }
    const pls = (d.players || []).length ? d.players.map(playerWords).join(' · ') : '<span class="mut">no player bound</span>';
    const others = S.devices.filter(x => x.id !== d.id);
    const delWord = DEVUI.del === d.id ? 'Delete now — players and reports stay' + (d.is_default && others.length ? `; ${esc(others[0].name)} becomes current` : '') : 'Delete';
    h += `<div class="st ${d.is_default ? 'done' : 'skip'}" data-dev="${esc(d.id)}"><div class="wh"><span class="sw">${d.is_default ? 'Current' : 'Not current'}</span><span class="tt"><b>${esc(d.name)}</b></span>
      ${edit ? `<span class="row" style="margin-left:auto">${d.is_default ? '' : '<button class="small" data-devdef>Make current</button>'}<button class="small ghost" data-devedit>Edit</button><button class="small ghost" data-devdel>${delWord}</button></span>` : ''}</div>
      <div class="small">Plays as ${d.profile_name ? esc(d.profile_name) : '<span class="warn">a profile no longer installed — choose another</span>'}</div>
      <div class="small">Players: ${pls}</div><div class="fixkinds" data-kinds="${esc(d.id)}"></div><div class="devmsg small mut"></div></div>`;
  }
  if (edit) h += `<details class="more" data-fold="dvadd" ${S.devices.length ? '' : 'open'}><summary>Add a device</summary><div class="row"><input id="dvname" maxlength="${DEVNAME_MAX}" autocomplete="off" placeholder="Living-room TV" aria-label="Device name">
    <select id="dvprof" aria-label="Profile it plays as">${profileOptions(newProfile(profileId()))}</select><button id="dvadd" class="${S.devices.length ? 'ghost' : ''}">Add device</button><span id="dvmsg" class="mut small"></span></div></details>`;
  return h;
}
// One device being edited: its name, profile and players (a player bound to
// another device is shown, not offered).
function deviceForm(d, players) {
  const offer = players.filter(p => p.state === 'mine' || (d.player_ids || []).includes(p.id));
  const known = new Set(offer.map(p => p.id));
  const gone = (d.players || []).filter(b => !known.has(b.id));
  const fromServer = splitKnown(unboundKnown()); // a player the media server knows binds like a seen one
  const box = (id, label, on, other) => `<label class="small" style="display:block"><input type="checkbox" data-pl="${esc(id)}" ${on ? 'checked' : ''} ${other ? 'disabled' : ''}> ${label}${other ? ` <span class="mut">— on ${esc(other.name)}</span>` : ''}</label>`;
  return `<div class="st need" data-dev="${esc(d.id)}"><div class="wh"><span class="sw">Editing</span><span class="tt"><b>${esc(d.name)}</b></span></div>
    <label>Name</label><input data-f="name" maxlength="${DEVNAME_MAX}" autocomplete="off" value="${esc(d.name)}">
    <label>Plays as</label><select data-f="profile">${d.profile_name ? '' : '<option value="">— choose a profile —</option>'}${profileOptions(d.profile_id)}</select>
    <label>Players</label>${offer.map(p => { const o = deviceOf(p.id); return box(p.id, playerWords(p), (d.player_ids || []).includes(p.id), o && o.id !== d.id ? o : null); }).join('')}
    ${gone.map(b => box(b.id, playerWords(b), true, null)).join('')}
    ${fromServer.recent.map(k => box(k.id, knownWords(k), false, null)).join('')}
    ${fromServer.older.length ? `<details class="small"><summary>Show older devices (${fromServer.older.length})</summary>${fromServer.older.map(k => box(k.id, knownWords(k), false, null)).join('')}</details>` : ''}
    ${offer.length || gone.length || fromServer.recent.length ? '' : '<div class="mut small">No player is confirmed as yours yet (below).</div>'}
    <div class="row" style="margin-top:10px"><button data-devsave>Save</button><button class="ghost" data-devcancel>Cancel</button><span class="devmsg small mut"></span></div></div>`;
}
// Under a player: the device it is bound to, or for an owner a way to make one from it.
function playerDeviceLine(p, edit) {
  const d = deviceOf(p.id);
  if (d) return `<div class="small">On your device <b>${esc(d.name)}</b>.</div>`;
  if (!edit || p.state !== 'mine' || !p.profile_id) return '';
  return `<div class="row small" style="margin-top:6px"><button class="small ghost" data-fromplayer="${esc(p.id)}">Make a device from this player</button><span class="devmsg mut"></span></div>`;
}
// What each device remembers about each kind of fix (GET /devices/{id}/fix-kinds): the kind's state
// now, then per player app its record — state, how it became known, the test film (linked to its fix
// in History), the date. An owner clears one record (two clicks), and the next plan with that kind
// offers a test again; anyone else is told that only the owner clears. A server without fixes keeps no
// such memory, and the box says so.
const KSTATE = {confirmed: ['ok', 'Plays right'], not_tested: ['', 'Not tested'], does_not_work: ['bad', 'Does not work']};
const kstate = s => `<span class="${(KSTATE[s] || [''])[0]}">${esc((KSTATE[s] || ['', s])[1])}</span>`;
const testFilm = c => !c.test_title ? '' : ' · tested with ' + (c.test_fix_id
  ? `<a class="tt" href="#/activity?t=history&a=fx-${esc(encodeURIComponent(c.test_fix_id))}">${esc(c.test_title)}</a>` : `<span class="tt">${esc(c.test_title)}</span>`);
function fixKindsHTML(k) {
  const owner = S.me.role === 'owner', recs = k.records || [];
  let h = `<div class="small" style="margin-top:6px"><b>Fixes it remembers</b></div>`;
  h += (k.kinds || []).map(x => `<div class="small">${kstate(x.state)} — ${esc(x.name)}</div>`).join('');
  if (!recs.length) return h + `<div class="mut small">Nothing tested yet: the first plan with a kind of fix tests one film of it here.</div>`;
  return h + `<ul class="plain small">` + recs.map(c => `<li data-krec="${esc(c.id)}">${kstate(c.state)} — ${esc(c.name || FIXKIND[c.recipe] || c.recipe)} <span class="mut">on ${esc(c.client)}</span>` +
    `${c.how ? ' · ' + esc(c.how) : ''}${testFilm(c)}${c.note ? ' · ' + esc(c.note) : ''} <span class="mut nw">${esc(when(c.updated_at))}</span>` +
    `${c.bound === false ? ' <span class="mut">(this app is not bound to the device now: not counted)</span>' : c.current === false ? ' <span class="mut">(an older version of this fix: not counted)</span>' : ''}` +
    `${owner ? ` <button class="small ghost" data-kclear>${DEVUI.kclear === c.id ? 'Clear now — forget this app’s record; the kind then counts from the other apps’ records' : 'Clear'}</button>` : ''}<span class="kmsg"></span></li>`).join('') + `</ul>` +
    (owner ? '' : `<div class="mut small">Only the owner clears a record.</div>`);
}
async function fixKindBoxes() {
  for (const box of document.querySelectorAll('[data-kinds]')) {
    let k;
    try { k = await api('/devices/' + encodeURIComponent(box.dataset.kinds) + '/fix-kinds'); }
    catch (e) { box.innerHTML = `<div class="mut small" style="margin-top:6px">${e.code === 'plans_unavailable' ? 'Fixes it remembers: none — this server runs without fixes.' : 'Fixes it remembers could not be read: ' + esc(e.message)}</div>`; continue; }
    drawFixKinds(box, k);
  }
}
function drawFixKinds(box, k) {
  box.innerHTML = fixKindsHTML(k);
  box.querySelectorAll('button[data-kclear]').forEach(b => b.onclick = async () => {
    const id = b.closest('[data-krec]').dataset.krec;
    if (DEVUI.kclear !== id) { DEVUI.kclear = id; drawFixKinds(box, k); return; }
    b.disabled = true;
    try { DEVUI.kclear = ''; drawFixKinds(box, await api('/devices/' + encodeURIComponent(box.dataset.kinds) + '/fix-kinds/' + encodeURIComponent(id), {method: 'DELETE'})); }
    catch (e) { b.disabled = false; const m = b.parentElement.querySelector('.kmsg'); m.className = 'kmsg bad'; m.textContent = ' ' + e.message; }
  });
}
// Runs one device write, shows its refusal next to the button, redraws on success.
async function devWrite(btn, req) {
  const box = btn.closest('[data-dev]') || btn.parentElement, msg = box.querySelector('.devmsg') || $('#dvmsg');
  btn.disabled = true;
  try { await req; DEVUI.edit = ''; DEVUI.del = ''; S.report = null; await loadDevices(); route(); }
  catch (e) { btn.disabled = false; if (msg) { msg.className = (msg.className.includes('devmsg') ? 'devmsg ' : '') + 'bad small'; msg.textContent = e.message; } }
}
function wireDevices() {
  const at = b => b.closest('[data-dev]').dataset.dev, path = id => '/devices/' + encodeURIComponent(id);
  document.querySelectorAll('button[data-devdef]').forEach(b => b.onclick = () => devWrite(b, api(path(at(b)), {method: 'PUT', json: {default: true}})));
  document.querySelectorAll('button[data-devedit]').forEach(b => b.onclick = () => { DEVUI.edit = at(b); DEVUI.del = ''; route(); });
  document.querySelectorAll('button[data-devcancel]').forEach(b => b.onclick = () => { DEVUI.edit = ''; route(); });
  // Two clicks: the first says what the second does.
  document.querySelectorAll('button[data-devdel]').forEach(b => b.onclick = () => {
    if (DEVUI.del !== at(b)) { DEVUI.del = at(b); route(); return; }
    devWrite(b, api(path(at(b)), {method: 'DELETE'}));
  });
  document.querySelectorAll('button[data-devsave]').forEach(b => b.onclick = () => {
    const row = b.closest('[data-dev]'), json = {name: row.querySelector('[data-f=name]').value.trim(),
      player_ids: Array.from(row.querySelectorAll('input[data-pl]:checked:not(:disabled)')).map(x => x.dataset.pl)};
    const prof = row.querySelector('[data-f=profile]').value; if (prof) json.profile_id = prof;
    devWrite(b, api(path(at(b)), {method: 'PUT', json}));
  });
  const add = $('#dvadd');
  if (add) add.onclick = () => devWrite(add, api('/devices', {method: 'POST', json: {name: $('#dvname').value.trim(), profile_id: $('#dvprof').value}}));
  document.querySelectorAll('button[data-fromplayer]').forEach(b => b.onclick = () => {
    const p = (S.players || []).find(x => x.id === b.dataset.fromplayer); if (!p) return;
    const base = fitDevName([fitDevName(p.device), fitDevName(p.client)].filter(Boolean).join(' — ')) || 'Device';
    devWrite(b, api('/devices', {method: 'POST', json: {name: uniqueDevName(base), profile_id: p.profile_id, player_ids: [p.id]}}));
  });
  // A player the media server knows: the profile its app suggests is preselected next to the button.
  document.querySelectorAll('button[data-fromknown]').forEach(b => b.onclick = () => {
    const k = (S.known || []).find(x => x.id === b.dataset.fromknown); if (!k) return;
    const base = fitDevName([fitDevName(k.device), fitDevName(k.client)].filter(Boolean).join(' — ')) || 'Device';
    devWrite(b, api('/devices', {method: 'POST', json: {name: uniqueDevName(base), profile_id: b.parentElement.querySelector('[data-kprof]').value, player_ids: [k.id]}}));
  });
}
// The players the media server knows but this service has not seen playing, newest activity first; for an
// owner each can become a device at once.
function knownPlayersHTML(edit) {
  const known = unboundKnown();
  if (!known.length) return '';
  let h = `<h3 style="margin-top:14px">${KNOWN_WORDS}</h3><div class="mut small" style="margin-bottom:8px">These apps signed in to your media server. Bind one to a device now; what it plays is learnt once something is watched on it.</div>`;
  const {recent, older} = splitKnown(known), row = k => `<div class="player" data-known="${esc(k.id)}"><div><b>${esc(k.device || 'unnamed device')}</b> <span class="mut small">${esc(k.client)} ${esc(k.client_version)}${k.last_activity ? ' · last active ' + esc(when(k.last_activity)) : ''}${k.last_user ? ' · last used by ' + esc(k.last_user) : ''}</span></div>` +
    (edit ? `<div class="row small" style="margin-top:6px"><select data-kprof aria-label="Profile it plays as">${profileOptions(k.suggested_profile || newProfile(profileId()))}</select><button class="small ghost" data-fromknown="${esc(k.id)}">Make a device from this player</button><span class="devmsg mut"></span></div>` : '') + `</div>`;
  h += recent.map(row).join('');
  if (older.length) h += `<details class="small"><summary>Show older devices (${older.length})</summary>${older.map(row).join('')}</details>`;
  return h;
}
screens.devices = async v => {
  const gen = routeGen; // the device list asks the media server and may answer after the page moved on
  let pl = {players: [], recording: false, capabilities: null}, obs = {watching: false}, sy = {symptoms: [], recent: [], kinds: []};
  try { [pl, obs, sy] = await Promise.all([api('/players'), api('/observations'), api('/symptoms'), loadDevices(), loadKnown()]); } catch (e) {}
  if (gen !== routeGen) return;
  S.players = pl.players || [];
  const cur = profileId(), caps = pl.capabilities || {}, chosen = deviceChosen(), d0 = device(), edit = canEditDevices();
  let h = `<h1>Devices</h1>`;
  h += hdr10PlusNote();
  h += sessionsRefusedNote('dev-sessions-refused');
  const list = pl.players || [];
  h += `<div class="card" id="devs">${devicesHTML(list)}</div>`;
  h += `<h2>Players seen on your media server</h2><div class="card">`;
  h += list.length ? '' : reportLine(pl.media_server_kind, pl.capabilities);
  if (!obs.watching) h += `<span class="mut">Playback watching is off, so the service learns nothing from real playback.</span> <a href="#/help?a=h-watch">How to turn it on →</a>`;
  else if (caps && caps.sessions === false) h += '<span class="mut">This kind of media server does not tell what is playing, so players cannot be discovered. Choose a profile below.</span>';
  else if (!list.length) h += '<span class="mut">None yet. Play any film on your device and it appears here.</span>';
  else {
    for (const p of list) {
      const n = p.plays || {};
      const fc = p.forecast_ready ? (p.profile_captured ? '✓ This app reported what it can play; used for an early forecast.' : '✓ Ready for an early forecast.')
        : esc(p.forecast_why) + (p.profile_captured && /^this app has not sent/.test(p.forecast_why || '') ? ' (A profile the media server passed for this app earlier is kept, but a forecast uses only the app\'s own device report.)' : '');
      h += `<details class="player" data-id="${esc(p.id)}"><summary class="row" style="justify-content:space-between"><div><b>${esc(p.device)}</b> <span class="mut small">${esc(p.client)} ${esc(p.client_version)} · last seen ${when(p.last_seen)}</span></div>
        <div class="small">${Object.keys(n).map(m => `<span class="${(METHOD[m] || [''])[0]}">${n[m]} × ${esc((METHOD[m] || ['', m])[1])}</span>`).join(' · ')}</div></summary>
        ${(p.last_reasons || []).length ? `<div class="small mut">Why the server last converted: ${p.last_reasons.map(r => esc(plain(r))).join(', ')}</div>` : ''}
        <div class="row small pq">
          <label>Yours? <select data-f="state"><option value="">not asked</option><option value="mine" ${p.state === 'mine' ? 'selected' : ''}>yes, mine</option><option value="not_mine" ${p.state === 'not_mine' ? 'selected' : ''}>not mine</option></select></label>
          <label>Where does a film open? <select data-f="opens_in"><option value="">not asked</option>${Object.keys(OPENS).map(k => `<option value="${k}" ${p.opens_in === k ? 'selected' : ''}>${OPENS[k]}</option>`).join('')}</select></label>
          <label>Profile <select data-f="profile_id"><option value="">none</option>${offeredProfiles(p.profile_id).map(q => `<option value="${esc(q.id)}" ${p.profile_id === q.id ? 'selected' : ''}>${esc(q.name)}${q.id === p.suggested_profile ? ' (suggested)' : ''}</option>`).join('')}</select></label>
          <span class="msg mut"></span></div>
        <div class="small ${p.forecast_ready ? 'ok' : 'mut'}">${fc}</div>${playerDeviceLine(p, edit)}${p.state === 'mine' && p.opens_in === 'in_app' && caps.client_profiles !== false ? `<div class="capture small" data-id="${esc(p.id)}" data-kind="${esc(pl.media_server_kind || '')}"></div>` : ''}</details>`;
    }
  }
  h += knownPlayersHTML(edit);
  h += `</div>`;
  // The profile picker: an owner sets the current device's profile here (or,
  // with no device yet, makes "My device"); anyone else sees it read-only.
  const top = h; h = '<div class="grid2">';
  for (const p of offeredProfiles(chosen ? cur : '')) {
    const mine = p.id === cur && chosen;
    const pick = !edit || mine ? '' : `<button data-pick="${esc(p.id)}">${d0 ? 'Use for ' + esc(d0.name) : 'This is my device'}</button>`;
    h += `<div class="card" style="margin:0"><h3>${esc(p.name)}</h3>
      <div class="small">${p.verified ? '<span class="ok">Verified</span>' : '<span class="warn">Tested on one device</span>'} · <span class="mut">Based on: ${esc(p.source)}</span></div>
      ${p.notes ? tuck('pn-' + p.id, `<div class="small">${esc(p.notes)}</div>`, 'What was measured') : ''}
      <div class="row" style="margin-top:10px">${mine ? `<span class="ok"><b>✓ ${d0 ? esc(d0.name) + ' plays as this' : 'Your device'}</b></span>` : pick}</div></div>`;
  }
  h += `</div><div class="mut small" style="margin-top:6px">Device not listed? <a href="#/help?a=h-profiles">Add a profile</a>.</div>`;
  const profiles = h; h = '';
  // "Problem with a film": what the viewer saw, kept apart from what the server reported.
  const title = x => x.title || 'Untitled file';
  if (!pl.recording) h += '<span class="mut">This server keeps no records, so reports cannot be saved.</span>';
  else if (!(sy.recent || []).length) h += '<span class="mut">Nothing has been watched yet. After you watch a film, it is offered here.</span>';
  else {
    h += `<div class="mut small">A report is kept as what you saw. It never changes a file by itself: a fix needs an established cause.</div>
      <label for="syitem">Film or episode you watched</label><select id="syitem">${sy.recent.map((r, i) => `<option value="${i}">${esc(title(r))} — ${esc(r.device)} · ${when(r.last_seen)} · ${esc((METHOD[r.method] || ['', r.method])[1])}</option>`).join('')}</select>
      <label for="sykind">What happened</label><select id="sykind">${(sy.kinds || []).map(k => `<option value="${k}">${esc(SYMPTOM[k] || k)}</option>`).join('')}</select>
      <label for="synote">Anything else <span class="mut">(optional)</span></label><input id="synote" maxlength="1000" autocomplete="off">
      <div class="row" style="margin-top:10px"><button id="sysave">Report</button><span id="symsg" class="mut small"></span></div>`;
  }
  if ((sy.symptoms || []).length) h += `<h3 style="margin-top:14px">Reported</h3><ul class="plain small">${sy.symptoms.slice(0, 10).map(x =>
    `<li><b>${esc(title(x))}</b> — ${esc(SYMPTOM[x.kind] || x.kind)}${x.note ? ': ' + esc(x.note) : ''} <span class="mut nw">${when(x.created_at)}</span></li>`).join('')}</ul>`;
  h = top + fold('profiles', 'TV profiles', profiles, !chosen) + fold('setups', 'Tested setups', setupsHTML()) + fold('problem', 'Report a problem', h);
  const was = openFolds(v), wasPlayers = new Set([...v.querySelectorAll('details.player[open]')].map(e => e.dataset.id));
  v.innerHTML = h;
  reopenFolds(v, was);
  v.querySelectorAll('details.player').forEach(e => { if (wasPlayers.has(e.dataset.id)) e.open = true; });
  document.querySelectorAll('button[data-pick]').forEach(b => b.onclick = () => devWrite(b,
    d0 ? api('/devices/' + encodeURIComponent(d0.id), {method: 'PUT', json: {profile_id: b.dataset.pick}})
      : api('/devices', {method: 'POST', json: {name: 'My device', profile_id: b.dataset.pick}})));
  wireDevices();
  // Only a seen player's questions are saved on change; a known one's profile choice waits for its button.
  document.querySelectorAll('.player[data-id] select').forEach(sel => sel.onchange = async () => {
    const row = sel.closest('.player'), msg = row.querySelector('.msg');
    msg.className = 'msg mut'; msg.textContent = 'Saving…';
    try { await api('/players/' + encodeURIComponent(row.dataset.id), {method: 'PUT', json: {[sel.dataset.f]: sel.value}}); S.report = null; route(); }
    catch (e) { msg.className = 'msg bad'; msg.textContent = e.message; }
  });
  const sb = $('#sysave');
  if (sb) sb.onclick = async () => {
    const r = sy.recent[+$('#syitem').value], msg = $('#symsg'); sb.disabled = true;
    try {
      await api('/symptoms', {method: 'POST', json: {item_id: r.item_id, source_id: r.source_id, player_id: r.player_id, title: r.title || '', kind: $('#sykind').value, note: $('#synote').value}});
      route();
    } catch (e) { msg.className = 'bad small'; msg.textContent = e.message; sb.disabled = false; }
  };
  await fixKindBoxes();
  await captureBoxes();
};

// The line over the players on Devices: what this kind of media server passes on about an app's device
// profile. Jellyfin's line names Jellyfin; a kind whose adapter reads no app report says so by its name.
const kindName = kind => (((S.settings || {}).media_server_kinds || []).find(k => k.kind === kind) || {}).name || 'this media server';
function reportLine(kind, caps) {
  const line = t => `<div class="mut small" style="margin-bottom:8px">${t}</div>`;
  if (!caps) return '';
  if (caps.client_profiles === false) return line(`Doctor does not read an app's device report from ${esc(kindName(kind))}, so it learns from what played on each player and from the profile you choose below.`);
  if (kind === 'jellyfin') return line("Jellyfin 12 no longer passes an app's device profile in its session, so Doctor reads the report the app itself sends.");
  return '';
}
// Where an app keeps its "Report playback capabilities to server" button, per kind of media server; a kind
// with no known path gets the general words.
const CAPTUREHOW = {jellyfin: ' (in Jellyfin for Android TV: Settings › Playback › Advanced playback preferences › Troubleshooting)'};
// The device-report window of each player that may have one. Its state is
// drawn into the player's own box, so that a refresh never touches the selects.
const captureOpen = c => !!c && ['waiting', 'found', 'invalid'].includes(c.state) && Date.parse(c.closes) > Date.now();
function captureHTML(c, kind) {
  const start = `<button class="ghost" data-cap="open">Read this app's device report</button>`;
  const cancel = `<button class="ghost" data-cap="cancel">Cancel</button>`;
  const row = b => `<div class="row" style="margin-top:8px">${b}<span class="capmsg mut small"></span></div>`;
  if (!c) return row(start);
  if (c.state === 'found') return `<div>The app sent its report: <b>${esc(c.model)}</b>, app version <b>${esc(c.client_version)}</b>. Is this your device?</div>` +
    row(`<button data-cap="confirm">Yes, use this report</button>${cancel}`);
  if (captureOpen(c)) return `<div>Now open the app on this device and press <b>Report playback capabilities to server</b> in its settings${CAPTUREHOW[kind] || ''}. Waiting until ${esc(when(c.closes))}.${c.state === 'invalid' ? ' <span class="warn">' + esc(c.note) + '</span>' : ''}</div>` + row(cancel);
  const last = c.state === 'confirmed' ? `<span class="ok">Device report read: ${esc(c.model)}, app version ${esc(c.client_version)}.</span>`
    : c.state === 'cancelled' ? '' : `<span class="warn">Not read: ${esc(c.note || 'the window closed before a usable report arrived')}</span>`;
  return (last ? `<div>${last}</div>` : '') + row(start);
}
async function captureBoxes() {
  const boxes = Array.from(document.querySelectorAll('.capture'));
  for (const el of boxes) {
    const path = '/players/' + encodeURIComponent(el.dataset.id) + '/profile-capture';
    let cur = null, shown = null;
    const draw = c => {
      cur = c;
      const h = captureHTML(c, el.dataset.kind);
      if (h !== shown) { shown = h; el.innerHTML = h; } // an unchanged window keeps its buttons and message
    };
    const load = async () => {
      try { draw(await api(path)); } catch (e) { if (e.code === 'no_capture') draw(null); }
    };
    el.onclick = async e => {
      const b = e.target.closest('button[data-cap]'); if (!b) return;
      b.disabled = true;
      const act = {open: ['', {method: 'POST'}], cancel: ['', {method: 'DELETE'}], confirm: ['/confirm', {method: 'POST', json: {model: (cur || {}).model}}]}[b.dataset.cap];
      try {
        const c = await api(path + act[0], act[1]);
        if (c.state === 'confirmed') { S.report = null; route(); return; } // the readiness sentence changes too
        draw(c);
      } catch (err) {
        const msg = el.querySelector('.capmsg');
        if (msg) { msg.className = 'capmsg bad small'; msg.textContent = err.message; }
        b.disabled = false;
      }
    };
    // A window whose time ran out is read once more, to show how it ended.
    el.refresh = () => captureOpen(cur) || (cur && cur.state === 'waiting') ? load() : null;
    await load();
  }
  // Not when the person has left the screen meanwhile.
  if (boxes.length && boxes[0].isConnected) timer = setInterval(() => boxes.forEach(el => el.refresh()), 5000);
}

// ---- Settings -------------------------------------------------------------------------
// Two cards: Connections and Replace files. Everything else is under "Show advanced", one closed group each
// (decision 2026-12-23-one-question-interface). A link to a section (?a=s-…) opens its group.
const SECTIONS = [['s-libraries', 'Libraries'], ['s-fixing', 'Schedule & storage'], ['s-alerts', 'Alerts'], ['s-access', 'Agents & access'], ['s-cleanup', 'Cleanup'], ['s-sharing', 'Share results'], ['s-system', 'System']];
const ADVANCED = 'dpd_settings_advanced';
// Why a settings control is off for this caller; '' for the owner.
const settingsOff = () => S.me.role === 'owner' ? '' : 'Only the owner changes settings' + (S.me.role ? `; this page signed in with a ${esc(S.me.role)} token` : '') + '.';
// A save button: off, with the reason beside it, for anyone but the owner.
const saveButton = (attr, label) => { const off = settingsOff(); return `<button ${attr} ${off ? 'disabled' : ''}>${label}</button>${disabledHint(off)}`; };
screens.settings = async v => {
  const gen = routeGen;
  try { S.settings = await api('/settings'); } catch (e) {}
  const [nsR, chR, wvR, pvR, ovR, cvR, fcR, rvR] = await Promise.allSettled([api('/settings/notifications'), api('/notifications/telegram/chats'),
    api('/settings/work'), api('/settings/placement'), api('/settings/originals'), api('/settings/connections'), api('/settings/forecast'), api('/settings/replace')]);
  if (gen !== routeGen) return;
  const val = p => p.status === 'fulfilled' ? p.value : null;
  const ns = val(nsR), chats = (val(chR) || {}).chats || [], wv = val(wvR), pv = val(pvR), ov = val(ovR), cv = val(cvR), rv = val(rvR), fx = (S.health || {}).fixes || {};
  S.arrAdding = '';
  const want = new URLSearchParams(location.hash.split('?')[1] || '').get('a') || '', off = settingsOff();
  if (SECTIONS.some(x => x[0] === want) || want === 's-forecast' || want === 's-notify' || want === 's-telegram') store.set(ADVANCED, '1');
  const adv = store.get(ADVANCED) === '1', none = '<p class="mut">Not available.</p>';
  const body = {
    's-libraries': pv ? placementHTML(pv, ov) : none,
    's-fixing': (fx.on ? '' : `<p>${offLine('Fixing', fx.off, FOFF, 'h-fixes')}</p>`) + (wv ? workHTML(wv) : none) + forecastHTML(val(fcR)) + fixTypesHTML(),
    's-alerts': `<div id="s-notify">${ns ? notifyHTML(ns, chats) : none}</div>`,
    's-access': `${wv ? agentSwitchesHTML(wv) : ''}<div id="access"></div>`,
    's-cleanup': '<div id="cleanup" class="mut">Loading…</div>', 's-sharing': sharingHTML(), 's-system': systemHTML((S.settings || {}).installation || []),
  };
  const mine = {'s-forecast': 's-fixing', 's-notify': 's-alerts', 's-telegram': 's-alerts'}[want] || want;
  v.innerHTML = `<div class="col"><h1>Settings</h1>${off ? `<p class="mut">${off}</p>` : ''}
    <section class="card" id="s-connections"><h2>Connections</h2>${serverHTML()}<div id="s-arr">${cv ? connectionsHTML(cv) : none}</div>${ns ? telegramRow(ns.telegram || {}) : ''}</section>
    <section class="card" id="s-replace"></section>
    <div class="acts"><button id="advtog" class="link" aria-expanded="${adv}" aria-controls="settings">${adv ? 'Hide advanced' : 'Show advanced'}</button></div>
    <div id="settings" class="${adv ? '' : 'hide'}">${SECTIONS.map(([id, name]) => `<details class="group" id="${id}" ${id === mine ? 'open' : ''}><summary>${esc(name)}</summary><div class="gbody">${body[id]}</div></details>`).join('')}</div></div>`;
  // A link to one app opens its form.
  const form = {'s-qbit': '#s-qbit details', 's-telegram': '#s-telegram'}[want], fd = form && $(form); if (fd) fd.open = true;
  const tog = $('#advtog');
  tog.onclick = () => { const on = $('#settings').classList.toggle('hide') === false; store.set(ADVANCED, on ? '1' : ''); tog.textContent = on ? 'Hide advanced' : 'Show advanced'; tog.setAttribute('aria-expanded', String(on)); };
  drawReplace(rv, () => screens.settings(v));
  wireServer(() => screens.settings(v));
  if (cv) wireConnections(cv);
  if (ns) wireNotify(v);
  if (wv) { wireWork(v, wv); wireAgentSwitches(v); }
  wireForecast();
  if (pv) { wirePlacement(v); wireOriginalsChoice(v); }
  await drawAccess();
  await drawCleanup(ov);
  await drawSharing();
};
// The Replace files card: the question with the answer in force picked.
function drawReplace(rv, again) {
  const box = $('#s-replace'); if (!box) return;
  QA = {pick: rv && (rv.answer === 'yes' || rv.answer === 'no') ? rv.answer : '', torrents: '', msg: ''};
  askQuestion(box, rv, {save: 'Save', now: rv && rv.answer}, again);
}
// The connected server's version, and whether this release was tested with it (fixes refused if not).
const serverVersionLine = m => {
  if (m.source === 'none' || !m.version_known) return '';
  const tested = (m.tested_versions || []).join(', ') || 'none';
  return m.version_tested ? `<div class="hide" id="ms-version">Version ${esc(m.version)}, tested with this release.</div>`
    : `<div class="small warn" id="ms-version">Version ${esc(m.version || '(not given)')} has not been tested with this release (tested: ${esc(tested)}): ${m.untested_allowed
      ? 'fixes run anyway, because PLAYDOCARR_ALLOW_UNTESTED_SERVER is on.' : 'reports only; fixes are refused until it runs a tested version, or PLAYDOCARR_ALLOW_UNTESTED_SERVER is on.'}</div>`;
};
// Connections: the media server (its kind, address and key, tested before it is saved).
function serverHTML() {
  const m = (S.settings || {}).media_server || {source: 'none'}, kinds = (S.settings || {}).media_server_kinds || [];
  const mOff = m.editable === false ? 'This server takes its connection from the container settings only.' : settingsOff(), open = m.source === 'none' || !m.version_known || S.kindPick;
  const name = (kinds.find(k => k.kind === m.kind) || {name: 'Media server'}).name;
  return `<div id="s-server"><details class="connform" ${open ? 'open' : ''}>${m.source === 'none' ? connRow('Media server', null, 'Connect') : connRow(name, m.version_known ? {ok: true} : null)}${serverFields(m.source === 'none' ? 'Connect' : 'Save', mOff)}</details>
    ${sessionsRefusedNote('ms-sessions-refused')}${serverVersionLine(m)}</div>`;
}
// The three fields and the button, the same on the first run.
function serverFields(button, off = '') {
  const m = (S.settings || {}).media_server || {source: 'none'};
  const kinds = (S.settings || {}).media_server_kinds || [], kind = S.kindPick || m.kind || (kinds[0] || {}).kind || 'jellyfin', same = kind === (m.kind || kind);
  const ad = kinds.find(k => k.kind === kind) || {name: 'Media server', url_example: 'http://media-server:8096', token_name: 'API key', token_help: ''}, kept = same && m.api_key_set;
  return `<label for="mkind">Server</label><select id="mkind">${kinds.map(k => `<option value="${esc(k.kind)}" ${k.kind === kind ? 'selected' : ''}>${esc(k.name)}</option>`).join('')}</select>
    <label for="murl">Address</label><input id="murl" placeholder="${esc(ad.url_example)}" autocomplete="off" inputmode="url" value="${esc(same ? m.url || '' : '')}">
    <label for="mkey">${esc(ad.token_name)}</label><input id="mkey" type="password" autocomplete="new-password" placeholder="${kept ? 'saved' : ''}">
    ${ad.token_help ? `<details class="small"><summary>Where to find it</summary><p class="mut">${esc(ad.token_help)}</p></details>` : ''}
    <div class="acts"><button id="msave" ${off ? 'disabled' : ''}>${button}</button></div>${off ? `<p class="mut">${off}</p>` : ''}<div id="mmsg" role="status"></div>`;
}
// The media server form's kind picker and "Test and save" (Settings and the first run): redraw()
// draws the form again for another kind; saved(answer) runs after the pair was accepted and saved.
function wireServer(redraw, saved) {
  const mk = $('#mkind'); if (mk) mk.onchange = () => { S.kindPick = mk.value; redraw(); };
  $('#msave').onclick = async () => {
    const b = $('#msave'), msg = $('#mmsg'); b.disabled = true; msg.className = 'mut small'; msg.textContent = 'Testing…';
    try {
      const r = await api('/settings/media-server', {method: 'PUT', json: {kind: ($('#mkind') || {}).value, url: $('#murl').value, api_key: $('#mkey').value}});
      // A key the server refuses its sessions is still saved (the reports work); the test warns.
      const refused = (r.media_server || {}).sessions_refused;
      S.kindPick = ''; msg.className = refused ? 'banner warn small' : 'banner ok small';
      msg.textContent = '✓ Connected to ' + (r.connected_to || 'the media server') + '. Saved.' + (refused ? ' ' + ((r.media_server || {}).sessions_refused_help || 'This key cannot see what is playing.') : '');
      S.settings = null; S.report = null; await loadBase();
      if (saved) { await saved(r); return; }
      // The card's own warning was drawn from the settings before this save: it goes when the new key sees playback.
      const old = $('#ms-sessions-refused'); if (old && !refused) old.remove();
    } catch (e) { msg.className = 'banner bad small'; msg.textContent = 'Not saved. ' + e.message; }
    b.disabled = false;
  };
}
// Connections: Radarr and Sonarr instances and one qBittorrent (decision 2026-11-22). Each is optional;
// with none set the service works as it does without them. It never deletes, moves, renames, pauses or
// searches anything there: the one thing it asks of Radarr or Sonarr is a rescan, and qBittorrent is
// only read. Each card saves on its own and is tested before it is saved; secrets are never shown back,
// except a webhook password the moment it is made.
const ARRNAME = {radarr: 'Radarr', sonarr: 'Sonarr'};
const ARREX = {radarr: ['http://radarr:7878', '/movies=/library/films', 'film'], sonarr: ['http://sonarr:8989', '/tv=/library/series', 'series']};
const QAUTH = {password: 'Username and password', api_key: 'API key (5.2 and later)', none: 'None'};
// The last "On Import" call from that Radarr or Sonarr.
const hintLine = h => !h ? '<div class="mut">Last import hint: none since the service started.</div>'
  : `<div>Last import hint ${esc(when(h.at))}${h.event ? ' (' + esc(h.event) + ')' : ''}: ${h.ok ? '<span class="ok">ok</span>' : `<span class="bad">${esc(h.code || 'refused')}</span>`}</div>`;
// The state of one connection at a glance: a tag, the app and its version, and when it was last asked.
const connTag = c => !c ? '<span class="mut">Not checked yet</span>' : c.ok ? '<span class="ok">✓ Connected</span>' : '<span class="bad">Not answering</span>';
// One app's row: its name, its state, and the word that opens its fields.
const connRow = (nm, c, word = 'Change') => `<summary class="conn"><b>${esc(nm)}</b>${word === 'Connect' ? '' : connTag(c)}<span class="do">${word}</span></summary>`;
// Telegram's row: its form is with the other alerts.
const telegramRow = t => `<div class="conn tg"><b>Telegram</b>${t.enabled ? '<span class="ok">✓ On</span>' : ''}<a href="#/settings?a=s-telegram">${t.enabled ? 'Change' : 'Connect'}</a></div>`;
// Radarr, Sonarr and qBittorrent: one row each, its fields behind Connect or Change.
function connectionsHTML(cv) {
  const list = cv.arr || [], off = settingsOff();
  let h = `<div id="connmsg" role="status"></div>`;
  for (const k of Object.keys(ARRNAME)) {
    const mine = list.filter(a => a.kind === k);
    h += mine.map(a => arrCardHTML(a, (S.arrFresh || {})[a.id])).join('');
    if (S.arrAdding === k) h += arrCardHTML({kind: k, rescan_after_fix: true});
    else if (!mine.length) h += `<div class="conn"><b>${ARRNAME[k]}</b><button class="link" data-addarr="${k}" ${off ? 'disabled' : ''}>Connect</button></div>`;
  }
  h += qbitHTML(cv.qbittorrent, cv.qbittorrent_auth_modes || Object.keys(QAUTH));
  S.arrFresh = null; // a new webhook password is shown once
  return h;
}
// One Radarr or Sonarr; a new one has no id yet. Its kind is fixed by the block it stands in. A saved
// one is a short row; its fields open with Change, and stay open while it does not answer.
function arrCardHTML(a, fresh) {
  const key = a.id || 'new', kind = a.kind || 'radarr', nm = ARRNAME[kind] || kind, ex = ARREX[kind] || ARREX.radarr, off = settingsOff();
  // Its folders are matched to this machine's by itself; a map is asked for only where that failed.
  const lost = ((a.paths || {}).folders || []).filter(x => !x.local), bad = a.last_check && !a.last_check.ok;
  const map = `${fieldLabel('am-' + esc(key), 'Folder map', undefined, `<code>${esc(ex[1])}</code>`)}
    <input id="am-${esc(key)}" data-f="map" autocomplete="off" placeholder="${esc(ex[1])}" value="${esc(a.path_map || '')}">`;
  let h = `<div data-arr="${esc(key)}" data-kind="${esc(kind)}">`;
  const note = a.id ? `<div data-arrnote role="status"></div>${lost.length && !bad ? `<p class="bad">Its folder <code>${esc(lost[0].folder)}</code> was not found here.</p>` : ''}` : '';
  h += a.id ? `<details class="connform" ${bad ? 'open' : ''}>${connRow(a.name || nm, a.last_check)}` : `<h3>${esc(nm)}</h3>`;
  h += `
    <label for="au-${esc(key)}">Address</label><input id="au-${esc(key)}" data-f="url" autocomplete="off" inputmode="url" placeholder="${esc(ex[0])}" value="${esc(a.url || '')}">
    <label for="ay-${esc(key)}">API key</label><input id="ay-${esc(key)}" data-f="key" type="password" autocomplete="new-password" placeholder="${a.api_key_set ? 'saved' : ''}">
    ${lost.length ? map : ''}<details class="small"><summary>More</summary>
    <label for="an-${esc(key)}">Name</label><input id="an-${esc(key)}" data-f="name" maxlength="60" autocomplete="off" placeholder="${esc(nm)}" value="${esc(a.name || '')}">
    ${lost.length ? '' : map}
    <label class="inl"><input type="checkbox" data-f="rescan" ${a.rescan_after_fix ? 'checked' : ''}> Rescan the ${ex[2]} after a fix</label>
    <label class="inl"><input type="checkbox" data-f="hint" ${a.import_hint ? 'checked' : ''}> Read new imports sooner (webhook)</label>`;
  if (a.id && a.import_hint) {
    const pw = fresh ? `<code class="nw">${esc(fresh)}</code> <span class="warn">copy it now</span>` : `set <button class="link" data-newsecret ${off ? 'disabled' : ''}>Make new</button>`;
    h += `<p>In ${esc(nm)}: Settings, Connect, Webhook, "On Import", POST.</p>
      <ul class="plain"><li>URL <code>${esc(location.origin + (a.webhook_path || ''))}</code></li><li>Username <code>${esc(a.webhook_username || '')}</code></li><li>Password ${pw}</li></ul>${hintLine(a.last_hint)}`;
  }
  return h + `${a.id ? `<button class="link" data-addarr="${esc(kind)}" ${off ? 'disabled' : ''}>Connect another ${esc(nm)}</button>` : ''}</details><div class="acts">${a.id ? `<button class="link danger" data-arrdel ${off ? 'disabled' : ''}>Remove</button>` : `<button class="ghost" data-arrcancel>Cancel</button>`}<button data-arrsave ${off ? 'disabled' : ''}>${a.id ? 'Save' : 'Connect'}</button></div><div data-arrmsg role="status"></div>${a.id ? '</details>' : ''}${note}</div>`;
}
// The qBittorrent card: at most one.
function qbitHTML(q, modes) {
  const d = q || {auth: 'password', hold_while_seeding: true}, off = settingsOff(), bad = q && q.last_check && !q.last_check.ok;
  return `<div id="s-qbit"><details class="connform" ${bad ? 'open' : ''}>${connRow('qBittorrent', q && q.last_check, q ? 'Change' : 'Connect')}
    <label for="qurl">Address</label><input id="qurl" autocomplete="off" inputmode="url" placeholder="http://qbittorrent:8080" value="${esc(d.url || '')}">
    <div data-qauth="password"><label for="quser">Username</label><input id="quser" autocomplete="off" value="${esc(d.username || '')}">
      <label for="qpass">Password</label><input id="qpass" type="password" autocomplete="new-password" placeholder="${q && q.password_set ? 'saved' : ''}"></div>
    <div data-qauth="api_key"><label for="qkey">API key</label><input id="qkey" type="password" autocomplete="new-password" placeholder="${q && q.api_key_set ? 'saved' : ''}"></div>
    <details class="small"><summary>More</summary><label for="qauth">Sign-in</label><select id="qauth">${modes.map(m => `<option value="${esc(m)}" ${m === d.auth ? 'selected' : ''}>${esc(QAUTH[m] || m)}</option>`).join('')}</select>
    <label class="inl"><input type="checkbox" id="qhold" ${d.hold_while_seeding ? 'checked' : ''}> Keep originals while they seed</label></details>
    <div class="acts">${q ? `<button id="qdel" class="link danger" ${off ? 'disabled' : ''}>Remove</button>` : ''}<button id="qsave" ${off ? 'disabled' : ''}>${q ? 'Save' : 'Connect'}</button></div><div id="qmsg" role="status"></div></details><div id="qnote" role="status"></div></div>`;
}
// A remove button asks once more before it removes.
const armed = b => { if (b.dataset.armed) return true; b.dataset.armed = '1'; b.textContent = 'Really remove?'; return false; };
function wireConnections(cv) {
  const box = $('#s-arr'); if (!box) return;
  // note is what happened, drawn on the card it is about (at), or above the cards.
  const redraw = (next, note, at) => {
    box.innerHTML = connectionsHTML(next); wireConnections(next);
    const m = (at && $(at)) || $('#connmsg'); if (!m || !note) return;
    m.className = 'banner ok small'; m.textContent = note; m.scrollIntoView({block: 'center'});
  };
  // An *arr list as the API takes it: the saved ones by id (an absent field keeps what is saved).
  const ids = skip => (cv.arr || []).filter(a => a.id !== skip).map(a => ({id: a.id}));
  const put = async (json, msg, done) => {
    try {
      const r = await api('/settings/connections', {method: 'PUT', json});
      S.arrFresh = {}; for (const a of r.arr || []) if (a.webhook_secret) S.arrFresh[a.id] = a.webhook_secret;
      S.arrAdding = ''; S.report = null; redraw(r, ...[].concat(typeof done === 'function' ? done(r) : done));
    } catch (e) { msg.className = 'banner bad small'; msg.textContent = 'Not saved. ' + e.message; return false; }
    return true;
  };
  // The plain answer after "Test and save": what answered, and its version.
  const answered = (nm, c) => c && c.ok ? `✓ Connected to ${nm}${c.version ? ' ' + c.version : ''}` : `${nm} is saved.`;
  box.querySelectorAll('[data-addarr]').forEach(b => b.onclick = () => { S.arrAdding = b.dataset.addarr; redraw(cv); });
  box.querySelectorAll('[data-arr]').forEach(card => {
    const id = card.dataset.arr === 'new' ? '' : card.dataset.arr, kind = card.dataset.kind, f = n => card.querySelector(`[data-f="${n}"]`), msg = card.querySelector('[data-arrmsg]');
    const form = () => ({kind: kind, name: f('name').value.trim(), url: f('url').value.trim(), api_key: f('key').value.trim(),
      path_map: f('map').value.trim(), rescan_after_fix: f('rescan').checked, import_hint: f('hint').checked});
    const save = card.querySelector('[data-arrsave]');
    if (save) save.onclick = async () => {
      save.disabled = true; msg.className = 'mut small'; msg.textContent = 'Testing…';
      const list = id ? (cv.arr || []).map(a => a.id === id ? Object.assign({id}, form()) : {id: a.id}) : ids('').concat([form()]);
      const old = (cv.arr || []).map(a => a.id);
      const done = r => { const a = (r.arr || []).find(x => id ? x.id === id : !old.includes(x.id)); return a ? [answered(a.name || ARRNAME[kind], a.last_check), `[data-arr="${CSS.escape(a.id)}"] [data-arrnote]`] : ['Saved.']; };
      if (!await put({arr: list}, msg, done)) save.disabled = false;
    };
    const ns = card.querySelector('[data-newsecret]');
    if (ns) ns.onclick = () => put({arr: (cv.arr || []).map(a => a.id === id ? {id, new_webhook_secret: true} : {id: a.id})}, msg, 'A new webhook password is made: paste it into ' + (ARRNAME[kind] || 'it') + '.');
    const del = card.querySelector('[data-arrdel]');
    if (del) del.onclick = () => { if (armed(del)) put({arr: ids(id)}, msg, 'Removed. Nothing was changed in ' + (ARRNAME[kind] || 'it') + ' itself.'); };
    const cancel = card.querySelector('[data-arrcancel]');
    if (cancel) cancel.onclick = () => { S.arrAdding = ''; redraw(cv); };
  });
  const auth = $('#qauth'), rows = () => document.querySelectorAll('[data-qauth]').forEach(d => d.classList.toggle('hide', d.dataset.qauth !== auth.value));
  if (auth) { auth.onchange = rows; rows(); }
  const qs = $('#qsave');
  if (qs) qs.onclick = async () => {
    const msg = $('#qmsg'); qs.disabled = true; msg.className = 'mut small'; msg.textContent = 'Testing…';
    const json = {qbittorrent: {url: $('#qurl').value.trim(), auth: auth.value, username: $('#quser').value.trim(), password: $('#qpass').value, api_key: $('#qkey').value.trim(), hold_while_seeding: $('#qhold').checked}};
    if (!await put(json, msg, r => [answered('qBittorrent', (r.qbittorrent || {}).last_check), '#qnote'])) qs.disabled = false;
  };
  const qd = $('#qdel');
  if (qd) qd.onclick = () => { if (armed(qd)) put({qbittorrent: null}, $('#qmsg'), 'qBittorrent removed. Nothing was changed in it.'); };
}

// Fixing: whether Jellyfin's dry run is asked, in the first run's words. Saved on its own; it takes effect
// without a restart. Read-only, with the reason, when the environment decides or the server has no dry run.
function forecastHTML(fc) {
  const head = `<div id="s-forecast"><h3>Jellyfin's forecast</h3><div class="card">`;
  if (!fc) return head + `<div class="mut small">The setting could not be read.</div></div></div>`;
  const off = forecastLocked(fc) || settingsOff();
  return head + `<div><label class="inl"><input type="checkbox" id="fcon" ${fc.enabled ? 'checked' : ''} ${off ? 'disabled' : ''}> ${FORECAST_QUESTION}</label> ${disabledHint(off)}</div>
    <div class="mut small">${FORECAST_ABOUT}</div>
    ${off ? '' : `<div class="row savebar">${saveButton('id="fcsave"', 'Save the forecast setting')}<span id="fcmsg" class="mut small" role="status"></span></div>`}</div></div>`;
}
function wireForecast() {
  const b = $('#fcsave'); if (!b) return;
  b.onclick = async () => {
    const msg = $('#fcmsg'); b.disabled = true; msg.className = 'mut small'; msg.textContent = 'Saving…';
    try {
      const fc = await api('/settings/forecast', {method: 'PUT', json: {enabled: $('#fcon').checked}});
      $('#s-forecast').outerHTML = forecastHTML(fc); wireForecast();
      const m = $('#fcmsg'); if (m) { m.className = 'ok small'; m.textContent = 'Saved: ' + (fc.enabled ? 'on.' : 'off.'); }
    } catch (e) { msg.className = 'bad small'; msg.textContent = e.message; b.disabled = false; }
  };
}

// Fixing: the kinds of fix this build runs. None is a switch on this page: the HDR10+, remux and added
// audio track ones are container settings (the added track also runs only in a library approved for it),
// the lossy one runs only per film you approve. Each says why it is as it is.
function fixTypesHTML() {
  const fx = (S.health || {}).fixes || {};
  return `<details class="more" data-fold="kinds"><summary>Kinds of fix</summary><div class="card">` + Object.keys(FIXNAME).map(k => {
    const o = (fx.remedies_off || []).find(x => x.remedy === k), on = !!fx.on && !o;
    const why = !fx.on ? 'Not changed here: fixes are off on this server.'
      : o && k === 'srt_sidecar' && o.code === 'switched_off' ? 'Off. Set PLAYDOCARR_SRT_FIX=on in the container settings to turn it on.'
      : o ? 'Off: ' + esc(remOffWords(o)) + ' — a container setting; change it there and restart.'
      : k === 'hdr10plus_to_hdr10' ? 'On. Not changed here: PLAYDOCARR_HDR10PLUS_FIX=off in the container settings turns it off.'
      : k === 'remux_to_mkv' ? 'On. Not changed here: PLAYDOCARR_REMUX_FIX=off in the container settings turns it off.'
      : k === 'add_eac3_track' ? 'On. Not changed here: PLAYDOCARR_AUDIO_FIX=off in the container settings turns it off. It also needs your approval per library, in Libraries.'
      : k === 'srt_sidecar' ? 'On. Not changed here: PLAYDOCARR_SRT_FIX=off in the container settings, or leaving it unset, turns it off. It loses the subtitles\' styling, so each film needs your yes.'
      : k === 'dv_p7_fel_to_p81' ? 'Not changed here: a lossy fix runs only for a film you approve on its plan, each with its own yes.' : 'Not changed here: always on while fixes are on.';
    return `<div style="margin-top:6px"><label class="nw inl"><input type="checkbox" disabled ${on ? 'checked' : ''}> ${esc(FIXNAME[k][0])}</label> ${disabledHint(why)}<div class="mut small">${esc(FIXNAME[k][1])}</div></div>`;
  }).join('') + `</div></details>`;
}

// Agents & access: what an agent may decide. A person's settings: the agent tools never offer them.
// Saved apart from the fix hours (PUT /settings/work keeps every field it is not sent).
function agentSwitchesHTML(wv) {
  const w = wv.settings || {};
  return `<div class="card"><h3>What an agent may decide</h3>
    <div><label class="nw inl"><input type="checkbox" id="wkagent" ${w.agent_may_approve_lossy ? 'checked' : ''}> An AI agent may approve lossy fixes</label></div>
    <div class="mut small">Off by default.</div>
    <div style="margin-top:10px"><label class="nw inl"><input type="checkbox" id="wkagentundo" ${w.agent_may_undo ? 'checked' : ''}> An AI agent may undo one fix at a time</label></div>
    <div class="mut small">On by default. No agent can undo a whole library.</div>
    <div class="mut small">Only a person can change these switches.</div>
    <div class="row savebar">${saveButton('id="agsave"', 'Save what agents may do')}<span id="agmsg" class="mut small"></span></div></div>`;
}
function wireAgentSwitches(v) {
  const b = $('#agsave'); if (!b) return;
  b.onclick = async () => {
    const msg = $('#agmsg'); b.disabled = true; msg.className = 'mut small'; msg.textContent = 'Saving…';
    try {
      await api('/settings/work', {method: 'PUT', json: {agent_may_approve_lossy: $('#wkagent').checked, agent_may_undo: $('#wkagentundo').checked}});
      await screens.settings(v); $('#s-access').scrollIntoView();
    } catch (e) { msg.className = 'bad small'; msg.textContent = e.message; b.disabled = false; }
  };
}

// Cleanup: the automatic purge per library (on only where the person chose to replace originals — that
// choice is the consent, decision 2026-12-07; changed in Libraries by the owner in person, never by an
// agent) and the retention purge list with the person's run.
// A purge consent that does not act on everything yet, by what the server says of the undone copies.
const purgeWaits = l => (l.undone_copies_purge ? '<b>on for copies you undid</b>; replaced originals wait' : '<b>waits</b>: you agreed to it, but nothing is deleted by itself') +
  ' until you allow the test fixes (<a href="#/home">Home</a>)' + (l.undone_copies_purge ? '' : ', apart from an original you asked to delete that could not go at once');
function autoPurgeHTML(ov) {
  const libs = (ov || {}).libraries || [];
  if (!libs.length) return '';
  return `<h3>Automatic purge</h3><div class="card small"><ul class="plain">${libs.map(l => {
    const o = l.originals || {};
    return `<li><code>${esc(l.root)}</code> — ${o.auto_purge
      ? l.delete_waits ? purgeWaits(l) : `<span class="ok">on</span>, by your choice to replace originals${o.auto_purge_since ? ' (' + esc(when(o.auto_purge_since)) + ')' : ''}: what is eligible is deleted by the service itself while nothing plays`
      : '<span class="mut">off</span>: only a run you start below deletes anything'}</li>`;
  }).join('')}</ul><div class="mut small">Changed in Libraries by the owner; an agent can never start or allow a purge.</div></div>`;
}
async function drawCleanup(ov) {
  const box = $('#cleanup'); if (!box) return;
  const p = await purgeHTML();
  box.className = '';
  box.innerHTML = autoPurgeHTML(ov) + (p || `<div class="card mut small">Nothing to clean up: this server runs without fixes, so it keeps no hidden copies.</div>`);
  wirePurge(() => drawCleanup(ov));
}

// Share results (release plan E8; decision 2026-12-11-share-results-person-sent). Off by default. When on,
// the server builds the report by allow-list and this screen shows it whole, as text; the person copies or
// downloads it and posts it through the project's issue form. The report, the form links and the hash of
// its rows come in one answer (GET /share/status?report=1), so they belong together. This page opens no
// connection but to this service: the form is a link the person follows, carrying only the template, a
// title, the profile id, the app and its version, without a Referer.
const SHARE_QUESTION = 'Prepare shareable player results? You review and post each report yourself.';
const SHARE_DOWNLOAD = "Downloading saves the report on this computer. Attaching it in GitHub uploads it at once, even if you close the form without posting, and anyone with the attachment's link can read it.";
// The most characters the issue form's Report field takes; a longer report is attached as a file.
const SHARE_FIELD_MAX = 65536;
// What a report holds and what posting it means (the decision's item 7 and 8), in plain words.
const SHARE_PRIVACY = [
  'What it holds: this service\'s version, the media server\'s kind and version, and for each of your own players — its device profile, its app and the app\'s version — what it did with each kind of file (container, video and audio format, HDR and Dolby Vision), what the media server forecast, what playback showed, whether that agrees with the shipped profile, and how many files. Never a film title, file name, folder, address, user name, or a device or server id.',
  'Posting needs a GitHub account. A posted report is public, under your GitHub account.',
  'GitHub sees your browser\'s IP address when you open the form, as with any web page. This service itself sends nothing.',
  'Posted reports are dedicated to the public domain (CC0-1.0): anyone may use them. The project corrects a device profile only after an independent confirmation and a reviewed change.',
  `To have a report removed, ask on the <a href="${PROJECT}/issues" target="_blank" rel="noreferrer noopener">project's issue tracker</a>: the maintainer can delete the issue. Copies others made before then may persist.`,
];
const sharingHTML = () => `<div class="card" id="sharecard"><div class="mut small">Loading…</div></div>`;
let shareFile = ''; // the blob address behind Download, one at a time
async function drawSharing() {
  const box = $('#sharecard'); if (!box) return;
  let st;
  try { st = await api('/share/status?report=1'); }
  catch (e) { box.innerHTML = `<div class="bad small">The sharing settings could not be read: ${esc(e.message)}</div>`; return; }
  if (!box.isConnected) return; // another screen opened meanwhile
  const off = settingsOff();
  let h = `<div><label class="inl"><input type="checkbox" id="shareon" ${st.prepare ? 'checked' : ''} ${off ? 'disabled' : ''}> ${esc(SHARE_QUESTION)}</label> ${disabledHint(off)}</div>
    ${off ? '' : `<div class="row"><button id="sharesave">Save</button><span id="sharemsg" class="mut small" role="status"></span></div>`}
    <details class="more small"><summary>What a report holds</summary><ul class="small">${SHARE_PRIVACY.map(p => `<li>${p}</li>`).join('')}</ul></details>`;
  if (!st.prepare) { box.innerHTML = h + `<div class="mut small">Off: no report is prepared.</div>`; wireSharing(); return; }
  if (st.report_error) { box.innerHTML = h + `<div class="bad small">No report to share: ${esc(st.report_error)}.</div>`; wireSharing(); return; }
  const text = JSON.stringify(st.report, null, 2), long = text.length > SHARE_FIELD_MAX, num = n => n.toLocaleString('en-US');
  h += `<h3 style="margin-top:12px">The report, exactly as you would post it</h3>
    <textarea id="sharejson" class="sharepre small" style="width:100%;box-sizing:border-box;font-family:monospace" rows="16" readonly aria-label="The report, exactly as you would post it"></textarea>
    <div class="row"><button id="sharecopy" class="ghost keep" type="button">Copy</button><a id="sharedl" class="btn ghost" download="player-results-${new Date().toISOString().slice(0, 10)}.json">Download</a><span id="sharecopymsg" class="mut small" role="status"></span></div>
    <div class="mut small">${SHARE_DOWNLOAD}</div>`;
  if (long) h += `<div class="warn small" style="margin-top:8px">This report is ${num(text.length)} characters long; the form's Report field takes ${num(SHARE_FIELD_MAX)}. Download it, attach the file in the form's Note field instead, and write "attached" in the Report field.</div>`;
  h += st.forms.length ? `<div class="small" style="margin-top:8px">` + st.forms.map(f =>
      `<div><a href="${esc(f.url)}" target="_blank" rel="noreferrer noopener">Open the report form</a>${st.forms.length > 1 ? ` <span class="mut">for ${esc(f.profile_id)} · ${esc(f.app)} ${esc(f.app_version)}</span>` : ''}</div>`).join('') +
      `<div class="mut small">${long ? 'Attach the downloaded file in the form' : 'Paste the report into the form'}; it opens on GitHub in a new tab.</div></div>`
    : `<div class="mut small" style="margin-top:8px">No results to share yet: a player counts once you confirmed it as yours on Devices, films open in its own app, and something was watched on it or forecast for it.</div>`;
  box.innerHTML = h;
  wireSharing();
  const ta = $('#sharejson');
  // The report is set as text, never as HTML. Download saves this very text, not a newer report.
  ta.value = text;
  if (shareFile) URL.revokeObjectURL(shareFile);
  shareFile = $('#sharedl').href = URL.createObjectURL(new Blob([ta.value], {type: 'application/json'}));
  $('#sharecopy').onclick = async () => {
    const m = $('#sharecopymsg');
    try { await navigator.clipboard.writeText(ta.value); m.textContent = 'Copied.'; } catch (e) { ta.select(); m.textContent = 'Selected: copy it with the keyboard.'; }
  };
  if (st.remind && S.me.role === 'owner') seenWhenReached(st.hash);
}
// Home stops reminding of the rows shown once the person reaches the section — through its link, which
// scrolls to it, or by scrolling — not on any visit to Settings. A newer set is refused and reminds again.
function seenWhenReached(hash) {
  const io = new IntersectionObserver(seen => {
    if (!seen.some(x => x.isIntersecting)) return;
    io.disconnect();
    api('/share/seen', {method: 'POST', json: {hash}}).catch(() => {});
  }, {threshold: 0.5});
  // The report itself, half of it on the screen: a section passed on the way to another is not shown.
  io.observe($('#sharejson'));
}
function wireSharing() {
  const b = $('#sharesave'); if (!b) return;
  b.onclick = async () => {
    const m = $('#sharemsg'); b.disabled = true;
    try { await api('/settings/sharing', {method: 'PUT', json: {prepare: $('#shareon').checked}}); await drawSharing(); }
    catch (e) { m.className = 'bad small'; m.textContent = e.message; b.disabled = false; }
  };
}

// What the diagnostics file holds and what it never holds, in plain words.
const DIAG_HELP = 'One file to attach when you report a problem. Paths, addresses, keys, film titles and device names are left out or replaced. Read it before you share it.';
// System: the version, the tools found, what is on, the diagnostics file, and (advanced) the container settings read at start.
function systemHTML(inst) {
  const hv = S.health || {}, an = hv.analysis || {}, fx = hv.fixes || {};
  const warns = ((S.settings || {}).warnings || []).map(x => `<div class="warn" data-syswarn>${esc(x)}.</div>`).join('');
  let h = `<div class="card small">${warns}<div>Version ${esc(hv.version || '?')}</div>
    <div>File analysis: ${an.on ? '<span class="ok">on</span>' : offLine('File analysis', an.off, AOFF, 'h-analysis')}</div>
    <div>Fixes: ${fx.on ? '<span class="ok">on</span>' : offLine('Fixing', fx.off, FOFF, 'h-fixes')}</div>
    <div>Tools: ${(hv.tools || []).map(t => esc(t.name) + (t.found ? ' ' + esc(t.version || '') : ' <span class="bad">(missing)</span>')).join(', ') || '—'}</div></div>`;
  // The problem-report file (GET /diagnostics) is the owner's; a read or agent sign-in would get 403.
  if (S.me.role === 'owner') h += `<div class="card small" id="diag"><a href="/api/v1/diagnostics" download>Download diagnostics</a>
    <div class="mut">${DIAG_HELP}</div></div>`;
  h += `<div class="adv"><h3>Container settings</h3><div class="mut small">Environment variables, read at start: change them there and restart. Secrets show only whether they are set.</div><div class="card"><table class="tbl"><tr><th>Setting</th><th>In force</th><th>What it is</th></tr>`;
  for (const s of inst) {
    const val = s.secret ? (s.is_set ? '<span class="ok">set</span>' : '<span class="mut">not set</span>') : (s.value ? `<code>${esc(s.value)}</code>` : '<span class="mut">empty</span>');
    h += `<tr><td data-l="Setting"><code class="nw">${esc(s.env)}</code></td><td data-l="In force">${val}${!s.secret && !s.is_set ? ' <span class="mut small">default</span>' : ''}</td><td data-l="What it is" class="small">${esc(s.about)}</td></tr>`;
  }
  return h + `</table></div><div class="mut small">Every setting is described in the <a href="${PROJECT}/blob/main/docs/product-spec.md#3-settings" target="_blank" rel="noopener noreferrer">product specification on the project page</a>.</div></div>`;
}
// A field label with an optional hint below it and, for a secret, a set / not set
// chip on the right.
const fieldLabel = (id, text, isSet, hint) => `<div class="lbl"><label for="${id}">${text}</label>${isSet === undefined ? '' : `<span class="chip ${isSet ? 'ok' : ''}">${isSet ? 'set' : 'not set'}</span>`}</div>${hint ? `<div class="hint">${hint}</div>` : ''}`;

// ---- Notifications (inside Settings) ----------------------------------------------
const SHAPE = {generic: 'Generic JSON (your own script, Home Assistant, n8n)', discord: 'Discord webhook', ntfy: 'ntfy', gotify: 'Gotify', apprise: 'Apprise API'};
const KIND = {finding: 'Files that will not play directly', job_done: 'File analysis finished, or a fixed copy is ready', job_failed: 'File analysis or a fix failed', purge: 'A cleanup you started has ended', seeding: 'Copies waiting for seeding to end'};
const TSRC = {saved: 'saved here', environment: 'from the container settings', none: 'not set'};
function statusLine(st) {
  st = st || {};
  const bits = [];
  if (st.last_ok) bits.push(`<span class="ok">last delivered ${esc(when(st.last_ok))}</span>`);
  if (st.last_error) bits.push(`<span class="bad">last failure ${esc(when(st.last_error_at))}: ${esc(st.last_error)}</span>`);
  if (st.webhook_set) bits.push('<span class="bad">a webhook is set on this bot, so it cannot poll — remove it in @BotFather or with deleteWebhook</span>');
  if (st.conflict) bits.push('<span class="bad">another program reads this bot\'s messages</span>');
  return bits.length ? bits.join(' · ') : '<span class="mut">nothing sent yet</span>';
}
// A secret field is never prefilled: it says "set" or "not set", and an empty
// field keeps what is saved.
const secretInput = (id, label, isSet, hint = '') => `${fieldLabel(id, label, isSet, hint)}
  <input id="${id}" type="password" autocomplete="new-password" placeholder="${isSet ? 'saved — leave empty to keep it' : 'paste it here'}">
  ${isSet ? `<label class="small mut nw inl"><input type="checkbox" data-clear="${id}"> Remove the saved value</label>` : ''}`;
const disabledHint = (why) => why ? `<span class="mut small">${why}</span>` : '';
function notifyHTML(ns, chats) {
  const w = ns.webhook || {}, t = ns.telegram || {}, ev = ns.events || [];
  let h = `<h3>Notifications</h3><div class="mut small">Messages carry titles only, never a key or a token.</div>`;
  h += `<div class="card"><h3>What to send</h3>${(ns.event_kinds || []).map(k => `<div><label class="nw inl"><input type="checkbox" data-kind="${esc(k)}" ${ev.includes(k) ? 'checked' : ''}> ${esc(KIND[k] || k)}${k === 'seeding' && !replaceOn() ? ' (not sent in this version: copies never replace originals yet)' : ''}</label></div>`).join('')}
    <div style="margin-top:6px"><label class="nw inl"><input type="checkbox" id="npaths" ${ns.include_paths ? 'checked' : ''}> Include file paths, not only titles</label></div>
    ${fieldLabel('nbase', 'Address of this page, for links in messages', undefined, 'With it, every question that needs you is sent too.')}
    <input id="nbase" placeholder="https://dpd.example.org" autocomplete="off" value="${esc(ns.external_base_url || '')}">
    <details class="sect" ${w.enabled ? 'open' : ''}><summary><span class="chev" aria-hidden="true"></span><b>Webhook</b> <span class="small ${w.enabled ? 'ok' : 'mut'}">${w.enabled ? 'on' : 'off'}</span></summary>
    <div class="small">${statusLine(w.status)}</div>
    <div style="margin-top:6px"><label class="nw inl"><input type="checkbox" id="wen" ${w.enabled ? 'checked' : ''}> Send to a webhook</label></div>
    <label for="wshape">Receiver</label><select id="wshape">${(ns.shapes || []).map(s => `<option value="${esc(s)}" ${s === w.shape ? 'selected' : ''}>${esc(SHAPE[s] || s)}</option>`).join('')}</select>
    ${secretInput('wurl', 'Address', w.url_set, 'Discord and Apprise addresses contain a token, so it is kept secret.')}
    <div data-shape="ntfy">${secretInput('wntfy', 'ntfy topic', w.ntfy_topic_set, 'On a public ntfy server the topic is the password.')}</div>
    <div data-shape="gotify">${secretInput('wgtok', 'Gotify application token', w.gotify_token_set)}
      ${fieldLabel('wgprio', 'Gotify priority', undefined, '0–10; 0 means 5.')}<input id="wgprio" type="number" min="0" max="10" value="${esc(w.gotify_priority || 0)}"></div>
    <div data-shape="generic">${secretInput('wsecret', 'Signing secret', w.secret_set, 'Optional; the body is signed with HMAC-SHA256 in the X-DPD-Signature header.')}</div>
    ${fieldLabel('whname', 'Extra header name', undefined, 'Optional, for a receiver behind a proxy.')}<input id="whname" autocomplete="off" value="${esc(w.header_name || '')}">
    ${secretInput('whval', 'Extra header value', w.header_value_set)}
    <div class="row" style="margin-top:12px"><button class="ghost" data-test="webhook" ${w.enabled ? '' : 'disabled'}>Send a test</button>${disabledHint(w.enabled ? '' : 'Turn the webhook on and save first.')}<span class="mut small" data-testmsg="webhook"></span></div></details>`;
  const bot = t.bot || {};
  h += `<details class="sect" id="s-telegram" ${t.enabled ? 'open' : ''}><summary><span class="chev" aria-hidden="true"></span><b>Telegram</b> <span class="small ${t.enabled ? 'ok' : 'mut'}">${t.enabled ? 'on' : 'off'}</span></summary>
    <div class="small">Delivery: ${statusLine(t.status)}</div>
    <div class="small">Bot: ${bot.running ? '<span class="ok">running</span>' : '<span class="mut">not running</span>'}${(bot.status || {}).last_error || (bot.status || {}).webhook_set || (bot.status || {}).conflict ? ' · ' + statusLine(bot.status) : ''}</div>
    <div style="margin-top:6px"><label class="nw inl"><input type="checkbox" id="ten" ${t.enabled ? 'checked' : ''}> Send to Telegram</label></div>
    ${secretInput('ttok', 'Bot token from @BotFather', t.token_set, 'Now: ' + esc(TSRC[t.token_source] || t.token_source) + '. One saved here wins over the container settings.')}
    <div class="mut small" style="margin-top:8px">Only chats paired with a one-time code get messages. Make a code, then open its link.</div>
    <div class="row" style="margin-top:10px"><button class="ghost" id="tpair" ${t.enabled && t.token_set ? '' : 'disabled'}>Make a pairing code</button>${disabledHint(t.enabled && t.token_set ? '' : 'Turn Telegram on, add the bot token and save first.')}<span id="tpairmsg" class="small"></span></div>
    <div class="small" style="margin-top:10px"><b>Paired chats</b>${chats.length ? chats.map(c => `<div class="row">chat ${esc(c.chat_id)} · since ${esc(when(c.paired_at))} <button class="ghost small" data-unpair="${esc(c.chat_id)}">Remove</button></div>`).join('') : ' <span class="mut">none yet</span>'}</div>
    <div class="row" style="margin-top:12px"><button class="ghost" data-test="telegram" ${t.enabled && chats.length ? '' : 'disabled'}>Send a test</button>${disabledHint(t.enabled && chats.length ? '' : 'Needs Telegram on and a paired chat.')}<span class="mut small" data-testmsg="telegram"></span></div></details>`;
  h += `<div class="row savebar">${saveButton('id="nsave"', 'Save notifications')}<span id="nmsg" class="mut small"></span></div></div>`;
  return h;
}
function wireNotify(v) {
  const shapeRows = () => document.querySelectorAll('[data-shape]').forEach(d => d.classList.toggle('hide', d.dataset.shape !== $('#wshape').value));
  $('#wshape').onchange = shapeRows; shapeRows();
  const clear = ids => ids.filter(id => (document.querySelector(`[data-clear="${id}"]`) || {}).checked);
  $('#nsave').onclick = async () => {
    const b = $('#nsave'), msg = $('#nmsg'); b.disabled = true; msg.className = 'mut small'; msg.textContent = 'Saving…';
    const wmap = {wurl: 'url', wntfy: 'ntfy_topic', wgtok: 'gotify_token', wsecret: 'secret', whval: 'header_value'};
    const body = {
      events: [...document.querySelectorAll('[data-kind]')].filter(x => x.checked).map(x => x.dataset.kind),
      include_paths: $('#npaths').checked, external_base_url: $('#nbase').value,
      webhook: {enabled: $('#wen').checked, shape: $('#wshape').value, header_name: $('#whname').value,
        gotify_priority: +$('#wgprio').value || 0, clear: clear(Object.keys(wmap)).map(id => wmap[id])},
      telegram: {enabled: $('#ten').checked, token: $('#ttok').value, clear: clear(['ttok']).length ? ['token'] : []},
    };
    for (const id of Object.keys(wmap)) body.webhook[wmap[id]] = $('#' + id).value;
    try { await api('/settings/notifications', {method: 'PUT', json: body}); await screens.settings(v); $('#s-notify').scrollIntoView(); }
    catch (e) { msg.className = 'bad small'; msg.textContent = e.message; b.disabled = false; }
  };
  document.querySelectorAll('button[data-test]').forEach(b => b.onclick = async () => {
    const msg = document.querySelector(`[data-testmsg="${b.dataset.test}"]`); b.disabled = true;
    msg.className = 'mut small'; msg.textContent = 'Sending…';
    try { await api('/notifications/test', {method: 'POST', json: {channel: b.dataset.test}}); msg.className = 'ok small'; msg.textContent = 'Delivered.'; }
    catch (e) { msg.className = 'bad small'; msg.textContent = e.message; }
    b.disabled = false;
  });
  const pair = $('#tpair');
  if (pair) pair.onclick = async () => {
    const msg = $('#tpairmsg'); pair.disabled = true; msg.className = 'mut small'; msg.textContent = 'Asking Telegram…';
    try {
      const c = await api('/notifications/telegram/pairing-code', {method: 'POST'});
      msg.className = 'small';
      msg.innerHTML = `Code <code>${esc(c.code)}</code>, valid until ${esc(when(c.expires_at))}. ${c.link ? `<a href="${esc(c.link)}" target="_blank" rel="noopener">Open @${esc(c.bot_username)} in Telegram</a>, press Start, then reload this page.` : 'Send <code>/start ' + esc(c.code) + '</code> to the bot.'}`;
    } catch (e) { msg.className = 'bad small'; msg.textContent = e.message; }
    pair.disabled = false;
  };
  document.querySelectorAll('button[data-unpair]').forEach(b => b.onclick = async () => {
    b.disabled = true;
    try { await api('/notifications/telegram/chats/' + encodeURIComponent(b.dataset.unpair), {method: 'DELETE'}); screens.settings(v); }
    catch (e) { b.disabled = false; b.textContent = e.message; }
  });
}

// ---- Work and placement (inside Settings) ------------------------------------------
// The fix queue obeys these. File analysis is not bound to the fix hours.
const DAY = {mon: 'Mon', tue: 'Tue', wed: 'Wed', thu: 'Thu', fri: 'Fri', sat: 'Sat', sun: 'Sun'};
const PRESET = {
  report_only: 'Report only — change nothing',
  side_by_side: 'Keep both — add the fixed copy next to the original',
  replace_keep_seeding: 'Replace at once; seeding continues from the hidden original',
  wait_for_one_link: 'Replace a film at once when it is not seeding, otherwise when seeding ends',
};
// Why a preset cannot act, in plain words; a reason the page has no words for is shown as the server says it.
const PRESET_WHY = {
  'replace gate not passed': 'not offered yet (it waits for an acceptance test)',
  'this filesystem refused the trial exchange, or both ways to park the original without overwriting': 'not available: this filesystem refused the trial swap of a file with its hidden copy',
};
const presetWhy = r => PRESET_WHY[r] || 'not available: ' + r;
const gbIn = b => +((b || 0) / 1e9).toFixed(3);
function blackoutRow(b, i, days) {
  return `<div class="card inner" data-bo="${i}"><div class="row small">${days.map(d =>
    `<label class="nw inl"><input type="checkbox" data-boday="${d}" ${(b.days || []).includes(d) ? 'checked' : ''}> ${esc(DAY[d] || d)}</label>`).join('')}
    <span class="mut">none ticked = every day</span></div>
    <div class="row"><span><label for="bos${i}">From</label><input id="bos${i}" type="time" data-bostart value="${esc(b.start)}"></span>
    <span><label for="boe${i}">To</label><input id="boe${i}" type="time" data-boend value="${esc(b.end)}"></span>
    <button class="ghost" style="align-self:flex-end" data-bodel="${i}">Remove</button></div></div>`;
}
function workHTML(wv) {
  const w = wv.settings, st = wv.status || {}, c = w.lossless_consent || {};
  const zone = st.time_zone_name ? st.time_zone_name + (st.time_zone && st.time_zone !== st.time_zone_name ? ' (' + st.time_zone + ')' : '') : (st.time_zone || '');
  let h = `<div class="mut small">Times are the server's clock${zone ? ' (' + esc(zone) + ')' : ''}; the container's TZ variable changes it.</div>`;
  const now = st.open ? '<span class="ok">open now</span>' : `<span class="mut">closed — ${esc(st.reason)}${st.next_open ? '; opens ' + esc(when(st.next_open)) : ''}</span>`;
  const clock = `<div class="small" id="wkclock">Fix hours ${esc(w.window_start)}–${esc(w.window_end)}${st.server_clock ? ', server time now ' + esc(st.server_clock) + (zone ? ' ' + esc(zone) : '') : ''}</div>`;
  h += `<div class="card"><h3>Fix hours</h3>${clock}<div class="small">${now}${wv.saved ? '' : ' · <span class="mut">defaults, not saved yet</span>'}</div>
    <div class="row"><span><label for="wkstart">From</label><input id="wkstart" type="time" value="${esc(w.window_start)}"></span>
    <span><label for="wkend">To</label><input id="wkend" type="time" value="${esc(w.window_end)}"></span></div>
    <div class="mut small" style="margin-top:6px">Fixes also wait while someone is watching.</div>
    <h3 style="margin-top:16px">Breaks</h3><div class="mut small">No fix starts inside a break.</div>
    <div id="bolist"></div><button class="ghost" id="boadd">Add a break</button>
    <h3 style="margin-top:16px">Limits</h3>
    <label for="wklimit">Rewrite at most, per night (GB)</label><input id="wklimit" type="number" min="1" step="any" value="${gbIn(w.nightly_rewrite_limit_bytes)}">
    <div class="adv"><label for="wkfactor">Free space to keep for temporary copies (× file size)</label><input id="wkfactor" type="number" min="1" max="10" step="0.05" value="${esc(w.scratch_reserve_factor)}"></div>
    <label for="wkfloor">Keep at least this much free on the library disk (GB)</label><input id="wkfloor" type="number" min="0" step="any" value="${gbIn(w.library_free_floor_bytes)}">
    <h3 style="margin-top:16px">Consent</h3>
    <div><label class="nw inl"><input type="checkbox" id="wkconsent" ${c.granted ? 'checked' : ''}> Lossless fixes may run without asking me each time</label></div>
    <div class="mut small">${c.granted ? 'Given ' + esc(when(c.at)) + '.' : 'Not given: every lossless fix waits for your approval.'} Lossy fixes always ask.</div>
    <label for="wknote">Note <span class="mut">(optional, for yourself)</span></label><input id="wknote" maxlength="200" autocomplete="off" value="${esc(c.note)}">
    <div class="mut small">Only a person can give this consent, never an agent.</div>
    <div class="row savebar">${saveButton('id="wksave"', 'Save fixing')}<span id="wkmsg" class="mut small"></span></div></div>`;
  return h;
}
function wireWork(v, wv) {
  let bos = (wv.settings.blackouts || []).map(b => Object.assign({}, b));
  const days = wv.weekdays || Object.keys(DAY);
  const read = () => document.querySelectorAll('[data-bo]').forEach(r => {
    const b = bos[+r.dataset.bo]; if (!b) return;
    b.days = [...r.querySelectorAll('[data-boday]')].filter(x => x.checked).map(x => x.dataset.boday);
    b.start = r.querySelector('[data-bostart]').value; b.end = r.querySelector('[data-boend]').value;
  });
  const draw = () => {
    $('#bolist').innerHTML = bos.length ? bos.map((b, i) => blackoutRow(b, i, days)).join('') : '<div class="mut small" style="margin:8px 0">None.</div>';
    document.querySelectorAll('[data-bodel]').forEach(b => b.onclick = () => { read(); bos.splice(+b.dataset.bodel, 1); draw(); });
  };
  draw();
  $('#boadd').onclick = () => { read(); bos.push({days: [], start: '18:00', end: '23:00'}); draw(); };
  $('#wksave').onclick = async () => {
    read();
    const b = $('#wksave'), msg = $('#wkmsg'); b.disabled = true; msg.className = 'mut small'; msg.textContent = 'Saving…';
    const body = {
      window_start: $('#wkstart').value, window_end: $('#wkend').value, blackouts: bos,
      nightly_rewrite_limit_bytes: Math.round(+$('#wklimit').value * 1e9),
      scratch_reserve_factor: +$('#wkfactor').value,
      library_free_floor_bytes: Math.round(+$('#wkfloor').value * 1e9),
      lossless_consent: {granted: $('#wkconsent').checked, note: $('#wknote').value},
    };
    try { await api('/settings/work', {method: 'PUT', json: body}); await loadBase(); await screens.settings(v); $('#s-fixing').scrollIntoView(); }
    catch (e) { msg.className = 'bad small'; msg.textContent = e.message; b.disabled = false; }
  };
}
// One library's filesystem check, in plain words.
function probeHTML(l) {
  const p = l.probe, c = (p || {}).capabilities || {};
  const sbs = (l.allowed_presets || []).find(a => a.preset === 'side_by_side') || {};
  let copies;
  if (!p) copies = '<span class="mut">not checked yet</span>';
  else if (p.error) copies = `<span class="warn">could not be checked</span> <span class="mut">(${esc(p.error)})</span>`;
  else if (sbs.filesystem_supports) copies = '<span class="ok">supported on this filesystem</span>';
  else copies = '<span class="bad">not supported on this filesystem</span>';
  const rep = (l.allowed_presets || []).find(a => a.preset === 'replace_keep_seeding') || {};
  const replacing = !replaceOn() ? '<span class="mut">not offered in this version</span>' : !p || p.error ? '<span class="mut">not known yet</span>'
    : rep.filesystem_supports ? `<span class="ok">supported on this filesystem</span>${l.member_disk ? ' <span class="mut">(through the pool\'s disk, see below)</span>' : ''}`
    : '<span class="warn">not supported on this filesystem</span>';
  return `<div class="probe small"><div><b>Copies next to originals:</b> ${copies}</div>
    <div><b>Replacing originals:</b> ${replacing}</div>
    <div class="mut">${c.fs_type ? esc(c.fs_type) + ' · ' : ''}${p ? 'Checked ' + esc(when(p.probed_at)) : 'Checked at start-up and on request'}
    · <button class="ghost small" data-probe="${esc(l.root)}">Check again</button> <span data-probemsg="${esc(l.root)}"></span></div></div>`;
}
// The originals choice of one library (decision 2026-12-07; GET/PUT /settings/originals/{root}): keep
// both, or replace the original with the checked copy and keep the original N days for undo (at once,
// 3, 14 or any number) — that choice is the consent, given in advance, that the held original is then
// deleted by itself. While the replace gate is shut, replace is off with "not offered in this version"
// and keep both is the answer.
const KEEPDAYS = [0, 3, 14];
// Why "Replace" is off while the replace gate is shut, once and in plain words (first run and Settings alike).
const REPLACE_LATER = 'Coming in a later version. For now a fix adds a checked copy next to the original.';
// In Settings this fieldset is the library's one control of its preset (the preset itself is shown
// read-only under Show advanced): opts.report adds "Report only" as a third answer, and opts.kbOff
// is why keep both cannot be chosen here (its filesystem refused it), '' when it can. The first
// run (opts.first) asks only keep both or replace, with nothing preselected; "Not now" there is the third answer.
function originalsChoiceHTML(o, sugg, whyNotBoth = '') {
  if (!o) return '';
  const id = esc(o.id), c = o.originals || {}, days = c.keep_original_days ?? 14, offer = (sugg && sugg.length ? sugg : KEEPDAYS);
  const rOff = o.replace_enabled ? '' : REPLACE_LATER, kbOff = c.choice === 'keep_both' ? '' : whyNotBoth;
  // The first run preselects nothing until the library has an answer: every part of it is the person's own.
  const custom = !offer.includes(days);
  const dayBox = n => `<label class="nw inl"><input type="radio" name="od${id}" value="${n}" ${!custom && days === n ? 'checked' : ''}> ${n === 0 ? 'delete at once' : plural(n, 'day')}</label>`;
  return `<fieldset class="orig" data-olib="${id}"><legend>What happens to the original of a fixed film</legend>
    <div><label class="nw inl"><input type="radio" name="oc${id}" value="report_only" ${c.choice === 'report_only' ? 'checked' : ''}> Report only</label> <div class="mut small">nothing in this library changes</div></div>
    <div><label class="nw inl"><input type="radio" name="oc${id}" value="keep_both" ${c.choice === 'keep_both' ? 'checked' : ''} ${kbOff ? 'disabled' : ''}> Keep both</label> <div class="mut small">twice the space, nothing is deleted</div> ${disabledHint(kbOff)}</div>
    <div><label class="nw inl"><input type="radio" name="oc${id}" value="replace" ${c.choice === 'replace' ? 'checked' : ''} ${rOff ? 'disabled' : ''}> Replace the original with the copy</label> ${disabledHint(rOff)}</div>
    <div class="${c.choice === 'replace' ? '' : 'hide'}" data-okeep>${torrentQuestionHTML(o)}
      ${replaceWaysHTML(o)}
      ${memberDiskHTML({settings: o, member_disk: o.member_disk, root: o.root}, o.replace_enabled)}
      <div class="small" style="margin-top:6px">Keep the original for undo:</div>
      <div class="row small">${offer.map(dayBox).join('')}<label class="nw inl"><input type="radio" name="od${id}" value="custom" ${custom ? 'checked' : ''}> <input type="number" min="1" max="36500" step="1" data-odays value="${custom ? esc(days) : ''}" aria-label="Days to keep the original" style="width:6rem"> days</label></div>
      <div class="small">${heldPurgeOn() ? 'By choosing replace you agree that the service deletes the original by itself, without asking again, once this time is up, the copy has played directly on your device and seeding has ended. A deleted original cannot come back.' : 'This version does not delete a replaced original by itself. By choosing replace you agree that a later version may, once this time is up; a deleted original cannot come back.'}</div></div>
    <div class="row" style="margin-top:8px">${saveButton(`data-osave="${id}"`, 'Save this choice')}<span class="mut small" data-omsg="${id}"></span></div></fieldset>`;
}
// The two ways to replace (owner decision 2026-12-22), and how many films waiting for a fix each concerns: the
// counts are read when Replace is picked, because they ask qBittorrent and the disk about every film.
const REPLACE_WAYS = [
  ['per_film', 'Replace when seeding ends; until then the copy sits beside the film', true],
  ['at_once', 'Replace at once; seeding continues from the hidden original', false],
];
function replaceWaysHTML(o) {
  const id = esc(o.id), now = (o.originals || {}).replace_when || 'per_film';
  return `<div class="small" style="margin-top:6px">When to replace:</div>
      ${REPLACE_WAYS.map(([w, text, rec]) => `<div class="small"><label class="inl"><input type="radio" name="ow${id}" value="${w}" ${now === w ? 'checked' : ''}> ${text}${rec ? ' <b>(recommended)</b>' : ''}</label></div>`).join('')}
      <div class="mut small" style="margin-top:6px">Seeding has ended when the torrent is stopped or removed. Without <a href="#/settings?a=s-connections">qBittorrent connected</a>, it is when the file is gone from your download folder.</div>
      <div class="mut small" data-oseed role="status" style="white-space:pre-line;margin-top:6px"></div>`;
}
// What the counts mean for the space, with no promise that a film never takes twice its space: a replaced original is
// held for the chosen days first. A film nothing could tell about is said as not known, never as a guess.
function seedingCountText(n) {
  if (!n.known) return 'How many films still seed is not known: ' + (n.reason || 'nothing to count from') + '.';
  if (!n.films) return 'No film of this library waits for a fix now.';
  const held = heldPurgeOn() ? 'replaced at once. Each takes twice its space until its original is deleted, after the time you choose below at the earliest' : 'replaced at once. Each original is held and keeps its space, because this version does not delete it by itself';
  const parts = [`${plural(n.films, 'film')} may need a fix${n.report_at ? ' (report of ' + when(n.report_at) + ', and the queue)' : ' (in the queue)'}.`];
  if (n.not_seeding) parts.push(`Not seeding: ${n.not_seeding} — ${held}.`);
  if (n.seeding) parts.push(`Still seeding, or linked from another folder: ${n.seeding} — each takes twice its space until that ends and its original is deleted, whichever way you choose above.`);
  if (n.not_known) parts.push(`Not known: ${n.not_known} — treated as still seeding.`);
  return parts.join('\n');
}
async function loadSeedingCount(fs) {
  const el = fs.querySelector('[data-oseed]');
  if (!el || el.dataset.asked) return;
  el.dataset.asked = '1'; el.textContent = 'Counting how many films still seed…';
  try { el.textContent = seedingCountText(await api('/settings/originals/' + encodeURIComponent(fs.dataset.olib) + '/seeding')); }
  catch (e) { delete el.dataset.asked; el.textContent = 'How many films still seed could not be read: ' + e.message; }
}
// Replacing needs one fact first (shared_path): when a torrent client seeds the library's own files, the
// original must stay, so only keep both or report only is possible. Asked beside the replace choice, here only.
function torrentQuestionHTML(o) {
  const id = esc(o.id), sp = o.shared_path === true ? 'yes' : o.shared_path === false ? 'no' : '';
  return `<label for="ps${id}">Does a torrent client seed straight from these files?</label><select id="ps${id}" data-f="shared_path">
        <option value="" ${sp === '' ? 'selected' : ''}>Not answered</option><option value="yes" ${sp === 'yes' ? 'selected' : ''}>Yes</option><option value="no" ${sp === 'no' ? 'selected' : ''}>No</option></select>
      <div class="mut small">“Yes” only when the torrent client downloads right into this folder.</div>`;
}
// after() runs once a choice is saved: Settings draws itself again; the first run moves on.
function wireOriginalsChoice(v, after = async () => { await screens.settings(v); $('#s-libraries').scrollIntoView(); }) {
  // "Check again" beside a pool that does not qualify: the trial runs anew and the step is drawn with its answer.
  v.querySelectorAll('button[data-mprobe]').forEach(b => b.onclick = async () => {
    const msg = b.nextElementSibling;
    b.disabled = true; msg.className = 'mut small'; msg.textContent = 'Checking…';
    try { await api('/filesystem-probes', {method: 'POST', json: {dir: b.dataset.mprobe}}); route(); }
    catch (e) { msg.className = 'bad small'; msg.textContent = e.message; b.disabled = false; }
  });
  document.querySelectorAll('[data-olib]').forEach(fs => {
    const id = fs.dataset.olib, keep = fs.querySelector('[data-okeep]'), n = fs.querySelector('[data-odays]'), b = fs.querySelector('[data-osave]');
    const picked = name => fs.querySelector(`input[name="${name}${CSS.escape(id)}"]:checked`);
    fs.querySelectorAll(`input[name="oc${CSS.escape(id)}"]`).forEach(r => r.onchange = () => {
      const rep = (picked('oc') || {}).value === 'replace';
      keep.classList.toggle('hide', !rep);
      if (rep) loadSeedingCount(fs);
    });
    if ((picked('oc') || {}).value === 'replace') loadSeedingCount(fs);
    n.onfocus = () => { fs.querySelector(`input[name="od${CSS.escape(id)}"][value="custom"]`).checked = true; };
    if (b) b.onclick = async () => {
      const msg = fs.querySelector('[data-omsg]'), pick = picked('oc'), say = (c, t) => { msg.className = c; msg.textContent = t; };
      if (!pick) { say('bad small', 'Choose keep both or replace first.'); return; }
      const json = {choice: pick.value};
      if (pick.value === 'replace') {
        const d = (picked('od') || {}).value;
        if (d === undefined || (d === 'custom' && n.value === '')) { say('bad small', 'Choose how long to keep the original.'); return; }
        // Deleting at once is its own choice, never a 0 (or a rounded 0.4) typed here.
        if (d === 'custom' && !(Number.isInteger(+n.value) && +n.value >= 1)) { say('bad small', 'Type a whole number of days, 1 or more, or choose “delete at once”.'); return; }
        json.keep_original_days = +(d === 'custom' ? n.value : d);
        const sp = fs.querySelector('[data-f="shared_path"]').value, md = fs.querySelector('[data-f="member_disk_replace"]');
        if (sp === '') { say('bad small', 'Answer first whether a torrent client seeds straight from these files.'); return; }
        if (sp === 'yes') { say('bad small', 'A torrent client seeds from these files, so the originals must stay: choose keep both.'); return; }
        if (!picked('ow')) { say('bad small', 'Choose when to replace.'); return; }
        json.shared_path = false;
        json.replace_when = (picked('ow') || {}).value || 'per_film';
        if (md && !md.disabled) json.member_disk_replace = md.checked;
      }
      b.disabled = true; say('mut small', 'Saving…');
      try { await api('/settings/originals/' + encodeURIComponent(id), {method: 'PUT', json}); await after(); }
      catch (e) { say('bad small', e.message); b.disabled = false; }
    };
  });
}
function placementHTML(pv, ov) {
  const libs = pv.libraries || [], origs = {};
  for (const o of (ov || {}).libraries || []) origs[o.id] = o;
  let h = `<h2>Libraries</h2><p class="mut">${replaceOn() ? 'Give one folder its own answer.' : 'Replacing originals is not offered in this version.'}</p>`;
  if (!libs.length) return h + `<div class="card mut small">No library folders are set, so there is nothing to place. <a href="#/help?a=h-libraries">How to set them →</a></div>`;
  for (const l of libs) {
    const s = l.settings;
    const allow = {}; for (const a of l.allowed_presets || []) allow[a.preset] = a;
    const cur = allow[s.preset], sbs = allow.side_by_side || {};
    // Keep both is off only where the stored probe saw the filesystem refuse it (the server refuses it there too).
    const kbOff = sbs.filesystem_supports === false && !sbs.allowed ? esc(presetWhy(sbs.reason)) : '';
    h += `<div class="card" data-lib="${esc(l.id)}"><h3><code>${esc(l.root)}</code></h3>${l.saved ? '' : '<div class="mut small">Defaults, not saved yet.</div>'}
      ${probeHTML(l)}
      ${originalsChoiceHTML(origs[l.id], (ov || {}).suggested_keep_days, kbOff)}
      ${cur && !cur.allowed && s.preset !== 'report_only' ? `<div class="small warn">The saved choice cannot act here: ${esc(presetWhy(cur.reason).replace(/^not available: /, ''))}.</div>` : ''}
      ${l.placement_note ? `<div class="small warn">${esc(cap1(l.placement_note))}.</div>` : ''}
      <details class="more" data-fold="lib-${esc(l.id)}"><summary>More for this folder</summary>${presetReadOnlyHTML(l, pv.presets || [], allow)}
      ${retentionHTML(l)}
      ${audioApprovalHTML(l)}
      <label for="pf${esc(l.id)}">Free space that must remain after a fix (GB)</label><input id="pf${esc(l.id)}" type="number" min="0" step="any" data-f="floor_bytes" value="${gbIn(s.floor_bytes)}">
      <label for="pl${esc(l.id)}">Name suffix of a side-by-side copy</label><input id="pl${esc(l.id)}" maxlength="40" autocomplete="off" data-f="label" value="${esc(s.label)}">
      <details class="sect adv"><summary><span class="chev" aria-hidden="true"></span>For replacing originals${replaceOn() ? '' : ' <span class="mut small">(not offered in this version)</span>'}</summary>
      <div style="margin-top:10px"><label class="nw inl"><input type="checkbox" data-f="hold_while_linked" ${s.hold_while_linked ? 'checked' : ''}> Keep a replaced original while anything else still links it</label></div></details>
      <div class="row savebar">${saveButton(`data-psave="${esc(l.id)}"`, 'Save this library')}<span class="mut small" data-pmsg="${esc(l.id)}"></span></div></details></div>`;
  }
  return h;
}
// The preset in force, shown only under Show advanced and read-only: it follows the originals
// choice above (report only, keep both, replace), so saving one never silently changes the other.
function presetReadOnlyHTML(l, presets, allow) {
  const s = l.settings, id = esc(l.id), opts = presets.map(p => {
    const a = allow[p];
    return `<option value="${esc(p)}" ${p === s.preset ? 'selected' : ''}>${esc(PRESET[p] || p)}${p === l.recommended ? ' (recommended)' : ''}${a && !a.allowed ? ' — ' + esc(presetWhy(a.reason)) : ''}</option>`;
  }).join('');
  return `<div class="adv"><label for="pp${id}">Preset in force</label><select id="pp${id}" disabled>${opts}</select> ${disabledHint('Read only: it follows “What happens to the original of a fixed film” above.')}</div>`;
}
const isReplacePreset = p => p === 'replace_keep_seeding' || p === 'wait_for_one_link';
// How long undone and left-over copies stay before a purge may delete them: their own line in
// the library card, because it drives the purge in this version whatever the originals choice.
// On a library that replaces originals the same days are the keep time chosen above, so the
// line only says so (one control per value); the library's save then sends no days.
function retentionHTML(l) {
  const s = l.settings, id = esc(l.id), d = s.retention_days;
  const auto = `<div class="small" data-autopurge="${id}">Automatic purge: ${s.auto_purge && l.delete_waits ? purgeWaits(l) : s.auto_purge ? `<b>on</b> — you agreed${s.auto_purge_since ? ' on ' + esc(when(s.auto_purge_since)) : ''} that it runs by itself when the time is up` : 'off — only a purge you start deletes anything, apart from an original you asked to delete that could not go at once (it goes at the next quiet moment)'}</div>`;
  if (isReplacePreset(s.preset))
    return `<div class="small" style="margin-top:10px">Undone and left-over copies${heldPurgeOn() ? ', and a replaced original,' : ''} are deleted after ${d === 0 ? 'no wait' : plural(d, 'day')}: the keep time chosen above.${heldPurgeOn() ? '' : ' A replaced original stays: this version does not delete one by itself.'}</div>${auto}`;
  return `<label for="pr${id}">Undone and left-over copies are deleted after (days)</label><input id="pr${id}" type="number" min="0" max="36500" step="1" data-f="retention_days" value="${esc(d)}">
    <div class="mut small">Never sooner; 0 means at the first quiet moment. <a href="#/settings?a=s-cleanup" data-jump="s-cleanup">Cleanup →</a></div>
    ${auto}`;
}
// The library's approval of added audio tracks: the owner's own switch, saved with the library. It is
// shown disabled, with the reason, for anyone but the owner and while the fix is off on this server
// (a control that is off always says why); a box that is off is never sent, so the saved choice stays.
function audioApprovalHTML(l) {
  const s = l.settings, fx = (S.health || {}).fixes || {};
  const o = (fx.remedies_off || []).find(x => x.remedy === 'add_eac3_track');
  const why = settingsOff() || (!fx.on ? 'Fixes are off on this server.'
    : o ? 'Adding audio tracks is off on this server: ' + esc(remOffWords(o)) + '.' : '');
  const since = s.add_audio_tracks && s.add_audio_tracks_since ? ' You approved it on ' + esc(when(s.add_audio_tracks_since)) + '.' : '';
  return `<div style="margin-top:10px"><label class="nw inl"><input type="checkbox" data-f="add_audio_tracks" ${s.add_audio_tracks ? 'checked' : ''} ${why ? 'disabled' : ''}> Add compatible audio tracks</label> ${disabledHint(why)}
    <div class="mut small">Adds one E-AC-3 track to films whose only problem is DTS or TrueHD sound; the original track stays. This approves every film in the library.${since} <a href="#/help?a=h-audio">More →</a></div></div>`;
}
// The owner's opt-in to replace through the pool's disk that holds the file: only where the check found a pool
// (member_disk), with the server's own list of what to know beside it. It can always be turned off; a box that
// cannot be turned on says why and is never sent.
function memberDiskHTML(l, replaceOn) {
  const s = l.settings, m = l.member_disk;
  if (!m) return '';
  const on = s.member_disk_replace, why = settingsOff() || (!m.available && !on ? 'Not possible here: ' + esc(m.reason || '') + '.' : '');
  const since = on && s.member_disk_replace_since ? ' You turned it on ' + esc(when(s.member_disk_replace_since)) + '.' : '';
  return `<div style="margin-top:10px"><label class="nw inl"><input type="checkbox" data-f="member_disk_replace" ${on ? 'checked' : ''} ${why ? 'disabled' : ''}> Replace through the pool's disk</label> ${disabledHint(why)}${l.root && !m.available && !settingsOff() ? ` <button class="ghost small" type="button" data-mprobe="${esc(l.root)}">Check again</button> <span class="small" role="status"></span>` : ''}
    <div class="mut small">A mergerfs pool cannot swap two files itself; this does it on the disk that holds the film.${replaceOn ? '' : ' Replacing originals is not offered in this version, so it changes nothing yet.'}${since}</div>
    ${on && !m.available ? `<div class="small warn">It cannot act now: ${esc(m.reason || '')}.</div>` : ''}
    ${m.available || on ? `<details class="more small"><summary>What to know</summary><ul class="plain small">${(m.caveats || []).map(c => `<li>${esc(c)}</li>`).join('')}</ul></details>` : ''}</div>`;
}
function wirePlacement(v) {
  document.querySelectorAll('button[data-psave]').forEach(b => b.onclick = async () => {
    const id = b.dataset.psave, card = document.querySelector(`[data-lib="${id}"]`), msg = document.querySelector(`[data-pmsg="${id}"]`);
    const f = n => card.querySelector(`[data-f="${n}"]`), sp = f('shared_path').value;
    // The preset is not sent; it follows the originals choice, saved by its own button. No days on a library that
    // replaces originals: there they are the keep time of that choice.
    const body = {
      shared_path: sp === '' ? null : sp === 'yes',
      hold_while_linked: f('hold_while_linked').checked,
      floor_bytes: Math.round(+f('floor_bytes').value * 1e9), label: f('label').value,
    };
    if (f('retention_days')) body.retention_days = Math.round(+f('retention_days').value);
    const au = f('add_audio_tracks'); if (au && !au.disabled) body.add_audio_tracks = au.checked;
    b.disabled = true; msg.className = 'mut small'; msg.textContent = 'Saving…';
    try { await api('/settings/placement/' + encodeURIComponent(id), {method: 'PUT', json: body}); await screens.settings(v); $('#s-libraries').scrollIntoView(); }
    catch (e) { msg.className = 'bad small'; msg.textContent = e.message; b.disabled = false; }
  });
  document.querySelectorAll('button[data-probe]').forEach(b => b.onclick = async () => {
    const msg = document.querySelector(`[data-probemsg="${CSS.escape(b.dataset.probe)}"]`);
    b.disabled = true; msg.className = 'mut'; msg.textContent = 'Checking…';
    try { await api('/filesystem-probes', {method: 'POST', json: {dir: b.dataset.probe}}); await screens.settings(v); $('#s-libraries').scrollIntoView(); }
    catch (e) { msg.className = 'bad'; msg.textContent = e.message; b.disabled = false; }
  });
}

// ---- Agents & access (inside Settings) ---------------------------------------------
// Named tokens and the newest audit entries; only an owner token manages them.
// A new token's secret lives only in the argument of the one draw right after
// its creation: never in S, never in the browser's storage, and the next draw
// drops it.
const ROLE = {agent: 'agent — the eleven agent tools only: checks, proposes plans, undoes one fix', read: 'read — sees everything, changes nothing', owner: 'owner — everything, also these tokens'};
const TSTATE = {live: ['done', 'Live'], expired: ['wait', 'Expired'], revoked: ['skip', 'Revoked']};
const OUTCOME = {ok: ['ok', 'done'], refused: ['mut', 'refused'], error: ['bad', 'failed']};
function tokenRow(t) {
  const s = TSTATE[t.state] || ['skip', t.state], live = t.state === 'live', revocable = t.state !== 'revoked';
  const end = t.revoked_at ? 'revoked ' + when(t.revoked_at) : t.expires_at ? (live ? 'expires ' : 'expired ') + when(t.expires_at) : 'does not expire';
  return `<div class="st ${s[0]}"><div class="wh"><span class="sw">${esc(s[1])}</span><span class="tt">${esc(t.name)}</span><span class="chip">${esc(t.role)}</span>${live && t.name === S.me.name ? '<span class="mut small">this page</span>' : ''}
    ${revocable ? `<button class="small" data-revoke="${esc(t.id)}">Revoke</button>` : ''}</div>
    <div class="mut small">created ${esc(when(t.created_at))} · last used ${t.last_used_at ? esc(when(t.last_used_at)) : 'never'} · ${esc(end)}</div></div>`;
}
// The plan, fix or decision an audit entry named, linked to its page; '' for any other target.
const auditTarget = ({route = '', target = ''}) => {
  const href = !target ? '' : route.includes('/plans/{id}') ? planHref(target) : route.includes('/fixes/{id}') ? '#/activity?t=history&a=fx-' + esc(encodeURIComponent(target))
    : route.includes('/decisions/{id}') ? decisionHref(target) : '';
  return href ? `<a href="${href}">${esc(target)}</a>` : '';
};
function auditHTML(rows) {
  if (!rows.length) return '<div class="mut small">Nothing recorded yet.</div>';
  return `<table class="tbl small"><tr><th>Time</th><th>Who</th><th>Client</th><th>Action</th><th>Target</th><th>Outcome</th></tr>` + rows.map(e => {
    const o = OUTCOME[e.outcome] || ['', e.outcome];
    return `<tr><td data-l="Time" class="nw">${esc(when(e.at))}</td><td data-l="Who">${esc(e.token_name || 'unidentified')} <span class="mut">${esc(e.role)}</span></td><td data-l="Client">${esc(e.client)}</td>` +
      `<td data-l="Action"><code>${esc(e.route || e.method)}</code></td><td data-l="Target">${auditTarget(e) || esc(e.target)}</td><td data-l="Outcome" class="${o[0]}">${esc(o[1])}${e.code ? ' <span class="mut">' + esc(e.code) + '</span>' : ''}</td></tr>`;
  }).join('') + '</table>';
}
// The owner account: its password changes here; an owner signed in with a token makes it here.
function accountCardHTML() {
  const has = !!(session && session.account_exists);
  return `<form class="card" id="acctform" autocomplete="on"><h3>Owner account</h3>
    <div class="mut small">${has ? 'The name and password you sign in with on this page. A new password signs out every other browser signed in with them.'
      : 'No owner account yet: you signed in with a code or token. Make one to sign in with a name and password.'}</div>
    <div class="row" style="margin-top:8px;flex-wrap:wrap;gap:8px">
      ${has ? '<input id="acurpw" type="password" autocomplete="current-password" aria-label="Current password" placeholder="Current password" style="flex:1;min-width:180px">'
        : '<input id="acname" type="text" autocomplete="username" aria-label="Name" placeholder="Name" style="flex:1;min-width:160px">'}
      <input id="acnewpw" type="password" autocomplete="new-password" aria-label="New password" placeholder="New password (8 characters or more)" style="flex:1;min-width:180px">
      <input id="acnewpw2" type="password" autocomplete="new-password" aria-label="New password again" placeholder="New password again" style="flex:1;min-width:180px">
      <button id="acsave" type="submit">${has ? 'Change password' : 'Make the account'}</button>
    </div><div id="acmsg" class="small" role="status"></div></form>`;
}
function wireAccountCard() {
  const f = $('#acctform'); if (!f) return;
  f.onsubmit = async ev => {
    ev.preventDefault();
    const msg = $('#acmsg'), pw = $('#acnewpw').value;
    if ([...pw].length < 8) { msg.textContent = 'The password needs 8 characters or more.'; return; }
    if (pw !== $('#acnewpw2').value) { msg.textContent = 'The two passwords differ.'; return; }
    const body = {new_password: pw};
    if ($('#acurpw')) body.current_password = $('#acurpw').value;
    if ($('#acname')) { body.name = $('#acname').value.trim(); if (!body.name) { msg.textContent = 'Choose a name.'; return; } }
    $('#acsave').disabled = true;
    try { await api('/account/password', {method: 'PUT', json: body}); await refreshSession(); await drawAccess(); $('#acmsg').textContent = 'Saved.'; }
    catch (e) { msg.textContent = e.message; $('#acsave').disabled = false; }
  };
}
async function drawAccess(secret) {
  const box = $('#access'); if (!box) return;
  if (S.me.role !== 'owner') {
    box.innerHTML = `<div class="card mut small">Tokens and recent actions need an owner token; this page uses ${S.me.role ? 'a ' + esc(S.me.role) + ' token' : 'no recognised token'}.</div>`;
    return;
  }
  let toks = [], rows = [], terr = '', aerr = '', origins = null, oerr = '';
  try { toks = (await api('/tokens')).tokens || []; } catch (e) { terr = e.message; }
  try { rows = (await api('/audit?limit=50')).entries || []; } catch (e) { aerr = e.message; }
  try { origins = ((await api('/settings/agents')).settings || {}).mcp_allowed_origins || []; } catch (e) { oerr = e.message; }
  let h = `<div class="mut small">A named token lets an AI agent, a script or another person use this service through its API with one role: <b>read</b> sees everything and changes nothing, <b>agent</b> reaches only the eleven agent tools (it checks the library, proposes plans of fixes and may undo one fix, never a setting), <b>owner</b> may do everything. Whether an agent may <a href="#/settings?a=wkagent" data-jump="wkagent">approve lossy fixes</a> and <a href="#/settings?a=wkagentundo" data-jump="wkagentundo">undo a fix</a> is set above.</div>`;
  h += accountCardHTML();
  h += `<div class="card"><h3>Tokens</h3>`;
  if (secret) h += `<div class="st need"><span class="sw">Shown once. Store it in your agent's settings now.</span>
    <div class="row" style="margin-top:6px"><input id="tkshow" class="mono" readonly autocomplete="off" value="${esc(secret)}" aria-label="The new token's secret" style="flex:1;min-width:200px"><button id="tkcopy">Copy</button><span id="tkcopymsg" class="mut small" role="status"></span></div>
    <div class="mut small">Send it as <code>Authorization: Bearer …</code>. This service keeps only its fingerprint, so a lost secret means a new token.</div></div>`;
  h += terr ? `<div class="bad small">${esc(terr)}</div>` : toks.length ? toks.map(tokenRow).join('') : '<div class="mut small">No named tokens yet.</div>';
  if (!terr) h += `<h3 style="margin-top:16px">New token</h3>
    ${fieldLabel('tkname', 'Name', undefined, 'Up to 40 letters, digits, spaces, - _ or . — say who or what uses it.')}<input id="tkname" maxlength="40" autocomplete="off">
    <label for="tkrole">Role</label><select id="tkrole">${Object.keys(ROLE).map(r => `<option value="${r}">${esc(ROLE[r])}</option>`).join('')}</select>
    ${fieldLabel('tkdays', 'Expires after (days)', undefined, '0 means it does not expire; at most 3650.')}<input id="tkdays" type="number" min="0" max="3650" step="1" value="0">
    <div class="row savebar"><button id="tkcreate">Create token</button><span id="tkmsg" class="mut small"></span></div>`;
  h += `</div><div class="card"><h3>Connecting an agent</h3><div class="small">An AI agent uses this service through the eleven agent tools, with an <b>agent</b> token; an owner or read token is refused there.
    <ul><li>MCP over the network (for example Open WebUI's “MCP (Streamable HTTP)”): <code>${esc(location.origin)}/mcp</code>, with the token as <code>Authorization: Bearer …</code>.</li>
    <li>OpenAPI tools (Open WebUI's tool servers, n8n): <a href="/api/v1/openapi-agent.yaml">/api/v1/openapi-agent.yaml</a>, with the same token.</li>
    <li>A desktop app that starts MCP servers itself: <code>playdocarr mcp</code>, with <code>PLAYDOCARR_SERVER</code> set to this address and <code>PLAYDOCARR_API_TOKEN</code> to the token.</li></ul></div>
    ${fieldLabel('mcporigins', 'Web pages allowed to call /mcp', undefined, 'One Origin per line, like https://chat.example.org. Empty means only agents and scripts, which send no Origin, may call it; a web page in a browser may not.')}
    ${oerr ? `<div class="bad small">${esc(oerr)}</div>` : `<textarea id="mcporigins" rows="3" class="mono" autocomplete="off" spellcheck="false">${esc((origins || []).join('\n'))}</textarea>
    <div class="row savebar">${saveButton('id="mcpsave"', 'Save allowed pages')}<span id="mcpmsg" class="mut small"></span></div>`}</div>`;
  h += `<div class="card"><h3>Recent actions</h3><div class="mut small">The newest 50 changes and refused requests. Settings changes record which fields changed, never their values.</div>${aerr ? `<div class="bad small">${esc(aerr)}</div>` : auditHTML(rows)}</div>`;
  box.innerHTML = h;
  wireAccountCard();
  const copy = $('#tkcopy');
  if (copy) copy.onclick = async () => {
    const f = $('#tkshow'), m = $('#tkcopymsg'); f.select();
    try { await navigator.clipboard.writeText(f.value); m.textContent = 'Copied.'; } catch (e) { m.textContent = 'Selected — copy it with the keyboard.'; }
  };
  const mk = $('#tkcreate');
  if (mk) mk.onclick = async () => {
    const msg = $('#tkmsg'); mk.disabled = true; msg.className = 'mut small'; msg.textContent = 'Creating…';
    try {
      const t = await api('/tokens', {method: 'POST', json: {name: $('#tkname').value.trim(), role: $('#tkrole').value, expires_in_days: Math.round(+$('#tkdays').value || 0)}});
      await drawAccess(t.secret); $('#s-access').scrollIntoView();
    } catch (e) { msg.className = 'bad small'; msg.textContent = e.message; mk.disabled = false; }
  };
  const os = $('#mcpsave');
  if (os) os.onclick = async () => {
    const msg = $('#mcpmsg'); os.disabled = true; msg.className = 'mut small'; msg.textContent = 'Saving…';
    const list = $('#mcporigins').value.split('\n').map(x => x.trim()).filter(Boolean);
    try { await api('/settings/agents', {method: 'PUT', json: {mcp_allowed_origins: list}}); await drawAccess(); $('#s-access').scrollIntoView(); }
    catch (e) { msg.className = 'bad small'; msg.textContent = e.message; os.disabled = false; }
  };
  // Two clicks: the first says what the second does.
  document.querySelectorAll('button[data-revoke]').forEach(b => b.onclick = async () => {
    if (!b.dataset.sure) { b.dataset.sure = '1'; b.textContent = 'Revoke now — it stops working at once'; return; }
    b.disabled = true;
    try { await api('/tokens/' + encodeURIComponent(b.dataset.revoke), {method: 'DELETE'}); await drawAccess(); }
    catch (e) { b.disabled = false; b.textContent = e.message; }
  });
}

// ---- Help -------------------------------------------------------------------------
// The one place for container settings (environment variable names) besides
// Settings → System.
screens.help = async v => {
  const hv = S.health || {};
  let h = `<h1>Help</h1><details class="group"><summary>What the labels mean</summary><div class="gbody"><table class="tbl">`;
  for (const k of Object.keys(VERDICT)) h += `<tr><td class="v ${VERDICT[k][0]}">${VERDICT[k][1]}</td><td class="small">${VERDICT[k][2]}</td></tr>`;
  for (const k of Object.keys(REMEDY)) h += `<tr><td><span class="tag ${REMEDY[k][0]}">${REMEDY[k][1]}</span></td><td class="small">${REMEDY[k][2]}</td></tr>`;
  h += `</table></div></details>`;
  h += `<details class="group"><summary>Where the device knowledge comes from</summary><div class="gbody"><ol class="small">
    <li><b>Observed</b> — the media server reported how a file was delivered to your device. Strongest.</li>
    <li><b>The app's own report</b> — what the app told the media server it can play. Used for an early forecast once you confirm the player is yours and opens films itself (Devices).</li>
    <li><b>Curated profile</b> — a file with its source and a verified flag.</li></ol>
    <div class="small mut">Two sources that disagree make the answer "Not known yet", and that never changes a file.</div></div></details>`;
  h += `<details class="group" id="h-hdr10plus-blind"><summary>HDR10+ on Emby</summary><div class="gbody"><div class="small">Emby does not tell HDR10+ from HDR10, so files that only fail because of HDR10+ are not found. Jellyfin and Plex tell them apart.</div></div></details>`;
  h += `<details class="group" id="h-analysis"><summary>Turning on file analysis</summary><div class="gbody"><div class="small">It needs <code>ffmpeg</code> and <code>dovi_tool</code> (both are in the official container image; elsewhere point <code>PLAYDOCARR_FFMPEG</code> and <code>PLAYDOCARR_DOVI_TOOL</code> at them) and the library folders in <code>PLAYDOCARR_LIBRARY_ROOTS</code>, mounted read-only. If the media server sees the files under other paths, set <code>PLAYDOCARR_PATH_MAP</code>. The service's user needs the right to read those folders. <code>PLAYDOCARR_ANALYSE=off</code> turns it off. Now: <b>${esc(offWords((hv.analysis || {}).off, AOFF) || 'it is on')}</b>.</div></div></details>`;
  h += `<details class="group" id="h-fixes"><summary>Turning on fixes, or a file is skipped</summary><div class="gbody"><div class="small">${replaceOn() ? 'A fix makes a new copy in the film\'s folder, so it needs:' : 'A fix adds a new copy next to the original, so it needs:'}
    <ol><li><code>mkvmerge</code> and <code>mkvpropedit</code> besides <code>ffmpeg</code> and <code>dovi_tool</code> (all are in the official image; elsewhere <code>PLAYDOCARR_MKVMERGE</code> and <code>PLAYDOCARR_MKVPROPEDIT</code>);</li>
    <li>the library folder mounted <b>read-write</b> for that library (read-only is enough for file analysis);</li>
    <li>the one-time lossless consent: Settings → Schedule & storage;</li><li>that library set to <b>Keep both</b>${replaceOn() ? ' or <b>Replace</b>' : ''} (what happens to the original), on a filesystem that supports it: Settings → Libraries.</li></ol>
    Every fix goes through a plan for one device: from the report, or from films you pick on the Library screen. A plan tests one film of each kind of fix first; play that copy on the device and say whether it played directly. When it did, the rest of that kind runs; when it did not, only that kind stops, and you are offered to undo the copy. A kind your device already confirmed needs no test. Fixes run one file at a time during your fix hours while nothing plays. A lossy film (full enhancement layer) waits on its plan for its own yes. An agent proposes plans too; what it may not approve waits for you under Needs you on Home.
    <code>PLAYDOCARR_FIX=off</code> turns fixes off. Now: <b>${esc(offWords((hv.fixes || {}).off, FOFF) || 'they are on')}</b>.
    <p><b>${esc(FIXNAME.hdr10plus_to_hdr10[0])}</b> — for a device that plays HDR10 but not HDR10+. ${esc(FIXNAME.hdr10plus_to_hdr10[1])} The device then plays the copy directly as HDR10, with the static metadata, without the scene-by-scene HDR10+ hints it cannot use. File analysis first confirms the file carries HDR10+.
    This fix is on by default; <code>PLAYDOCARR_HDR10PLUS_FIX=off</code> turns it off. Like every fix it writes nothing until a library is set to Keep both and the lossless consent is given. It also needs <code>hdr10plus_tool</code> (if it is not on the PATH, point <code>PLAYDOCARR_HDR10PLUS_TOOL</code> at it). Now: <b>${esc(!(hv.fixes || {}).on ? 'fixes are off' : (hv.fixes.remedies_off || []).filter(o => o.remedy === 'hdr10plus_to_hdr10').map(remOffWords).join('; ') || 'it is on')}</b>.</p>
    <p id="h-remux"><b>${esc(FIXNAME.remux_to_mkv[0])}</b> — for a device that plays every stream of a file but not its file type (an MPEG-TS, MP4 or AVI file on a device that plays Matroska). Only the file type changes: every video, audio and subtitle stream is copied unchanged into a new <code>.mkv</code> file beside the original, which stays. Before the copy is offered it is checked against the original: every stream bit for bit, the timeline of each stream, the tracks and their order, the chapters, the duration and decoded pictures at five points. A file with a stream the copy would drop, or a file type no check covers yet, is refused before anything is written. It is always written beside the original, never in its place, whatever the library's originals choice.
    This fix is on by default; <code>PLAYDOCARR_REMUX_FIX=off</code> turns it off. Like every fix it writes nothing until a library is set to Keep both and the lossless consent is given. Now: <b>${esc(!(hv.fixes || {}).on ? 'fixes are off' : (hv.fixes.remedies_off || []).filter(o => o.remedy === 'remux_to_mkv').map(remOffWords).join('; ') || 'it is on')}</b>.</p>
    <p id="h-audio"><b>${esc(FIXNAME.add_eac3_track[0])}</b> — for a device that plays a Matroska film's picture but not its DTS or TrueHD sound, and plays E-AC-3. The copy keeps every original stream unchanged, bit for bit, and adds one E-AC-3 track made from the original sound track; nothing is removed, and the original file stays beside the copy. The new track becomes the default one, so the device picks it by itself; the original track stays in the copy and can still be chosen in the player. Before the copy is offered it is checked against the original: every original stream bit for bit, the timelines, tracks, chapters and duration, the new track's format, start and end, and its sound at five points (as loud as the original, in step with it, silent where it is silent) and decoded pictures at five points. A film whose sound track the fix cannot work from is refused before anything is written; a copy that fails any check is deleted and never offered. It is always written beside the original, never in its place, whatever the library's originals choice. Because the new track is newly encoded, the fix runs only in a library you approve for it (<a href="#/settings?a=s-libraries">Settings → Libraries</a>, "Add compatible audio tracks"); that approval covers every film in the library, and no film needs a yes of its own.
    This fix is on by default; <code>PLAYDOCARR_AUDIO_FIX=off</code> turns it off. It writes nothing until you approve a library for added tracks (Settings → Libraries), and that approval is off by default. Now: <b>${esc(!(hv.fixes || {}).on ? 'fixes are off' : (hv.fixes.remedies_off || []).filter(o => o.remedy === 'add_eac3_track').map(remOffWords).join('; ') || 'it is on')}</b>.</p>
    <p id="h-srt"><b>${esc(FIXNAME.srt_sidecar[0])}</b> — for a device whose app shows styled (ASS/SSA) subtitles only by burning them into the picture, so turning them on makes the media server convert the whole video. An SRT file made from the subtitle track a playback had on, else the one you picked, else the one the film shows by default, is written beside the film as <code>&lt;film name&gt;.&lt;language&gt;.srt</code> (<code>.forced</code> before <code>.srt</code> for a forced track), which Jellyfin, Emby and Plex list as a subtitle of that film; the device then shows it without converting the video. The film itself is not touched. The SRT keeps the text and timing of every line; the styling is lost (positions, fonts, colours, karaoke effects), so each film needs your yes on its plan. Before the file is offered it is checked against the track: every line that shows words has its cue, each within 1 ms of the line's start and end, with the same words. When nothing says which of several tracks is turned on, the film is only reported, and its row on the Library page lists the tracks: pick yours there. The pick is for that very file and is dropped when the file changes. Plex does not say why it converts a film, so there neither the playback's track nor a pick applies: the SRT is made only from the track the film shows by default. A track the check cannot prove (a film whose timeline does not start at zero, drawings, hard spaces or comments the conversion would show as text) is refused; a file that fails any check is deleted and never offered. An SRT already there under that name is never written over. Undo hides the file again, and the retention purge removes it like any undone copy.
    This fix is off by default (it loses the subtitles' styling); <code>PLAYDOCARR_SRT_FIX=on</code> turns it on. Now: <b>${esc(!(hv.fixes || {}).on ? 'fixes are off' : (hv.fixes.remedies_off || []).filter(o => o.remedy === 'srt_sidecar').map(remOffWords).join('; ') || 'it is on')}</b>.</p></div></div></details>`;
  h += `<details class="group" id="h-libraries"><summary>Library folders</summary><div class="gbody"><div class="small">Set them in <code>PLAYDOCARR_LIBRARY_ROOTS</code> (separated by <code>:</code>). At start, and when you press Check again, each folder gets a harmless trial in a temporary subfolder: can a file be added there without any chance of overwriting another? Only that trial decides whether copies are offered; the filesystem name is shown for information. Temporary files go to <code>PLAYDOCARR_SCRATCH_DIR</code>.</div></div></details>`;
  h += `<details class="group" id="h-watch"><summary>Playback watching</summary><div class="gbody"><div class="small">While the service runs it asks the media server what is playing and how (directly or converted). That is the strongest evidence it has. For a test copy it notes what played on the device and asks you once; it never answers a test for you. <code>PLAYDOCARR_WATCH_PLAYBACK=off</code> turns it off.</div></div></details>`;
  h += `<details class="group" id="h-arr"><summary>Radarr, Sonarr and qBittorrent</summary><div class="gbody"><div class="small">All three are optional; set them in <a href="#/settings?a=s-arr">Settings → Connections</a>. Each is tested before it is saved, and its key or password is never shown again.
    <p><b>Radarr and Sonarr.</b> After a fix, a later replace or an undo, this service asks Radarr (films) or Sonarr (series) to rescan that one item, so it keeps pointing at the right file. It then reads the item again: if Radarr or Sonarr took the new copy as its file, or lost the file, the fix shows a warning and you decide; nothing is done about it automatically. Where a copy took its original's place${replaceOn() ? '' : ' (not offered in this version)'}, the warning also says when Radarr or Sonarr still describes the old file: use Refresh &amp; Scan on the film or series there. The "On Import" webhook, off by default, only lets a newly imported file be read sooner: it never starts a fix and never skips your fix hours. If Radarr or Sonarr sees the files under other paths than this service, give the path map, for example <code>/movies=/library/films</code>. This service never deletes, moves, renames, monitors or searches anything there; the rescan is the only thing it asks.</p>
    <p><b>qBittorrent.</b> Read only: it decides whether a file is still seeding. Radarr's or Sonarr's import record names the torrent, and qBittorrent says whether it still seeds; a torrent with a file of the same name and size can only hold an original, never release one; otherwise the links to the file on disk decide, as without qBittorrent. A file still seeding keeps its original. If qBittorrent cannot be read the answer is "not known", never "not seeding". It never pauses, deletes, rechecks or moves a torrent.</p></div></div></details>`;
  h += `<details class="group" id="h-seeding"><summary>Seeding</summary><div class="gbody"><div class="small">Only where a library lets a copy replace its original once seeding ends${replaceOn() ? '' : ' (not offered in this version)'}: the copy plays at once, and its original stays until seeding ends, so the film takes twice its space until then. Seeding has ended when qBittorrent says that the torrent is stopped or gone; that needs qBittorrent connected and the film imported by Radarr or Sonarr. Without that only the file itself can tell: the copy waits until the download folder no longer holds the same file, even if the torrent was stopped long ago. The service looks once an hour and replaces after two such looks in a row. Home lists those copies, and the "Seeding" notification batches the news, at most one message an hour and usually held while fixes run, so a night of fixes mostly gives one message, not one per film (news older than a day goes out anyway): which started waiting, whose seeding ended (the copy then replaces its original when nothing plays) and which no longer wait. Titles only, and the signal in words; the library's originals choice in <a href="#/settings?a=s-libraries">Settings → Libraries</a> decides whether copies replace originals at all.</div></div></details>`;
  h += `<details class="group" id="h-profiles"><summary>Adding a device profile</summary><div class="gbody"><div class="small">Profiles are JSON files in the folder <code>PLAYDOCARR_PROFILES_DIR</code>; the format and the rules are in the project's <code>profiles/README.md</code>. A profile names its source and starts unverified. Contributions are welcome.</div></div></details>`;
  h += `<details class="group" id="h-token"><summary>Signing in</summary><div class="gbody"><div class="small">When the service listens beyond this computer the page asks you to sign in. The first time, use the one-time setup code the service printed to its log at start (for a container: <code>docker logs</code>); it works once, for an hour. Later, sign in with the token set in <code>PLAYDOCARR_API_TOKEN</code> or a named token made under Settings → Agents &amp; access — make an owner token for yourself if you signed in with the setup code. The page keeps a session cookie, never the token; <b>Log out</b> ends the session, and so does a restart of the service. With a read token the page hides the buttons that would change something.</div></div></details>`;
  h += `<details class="group"><summary>For scripts and AI agents</summary><div class="gbody"><div class="small">Everything this page does goes through the HTTP API: <a href="/api/v1/openapi.yaml">/api/v1/openapi.yaml</a>. The same functions are in the command line (<code>playdocarr report</code>, <code>playdocarr device</code>, <code>playdocarr analyse</code>, <code>playdocarr fix</code>). An AI agent gets its own eleven tools and an <b>agent</b> token: over MCP at <code>${esc(location.origin)}/mcp</code>, as OpenAPI tools from <a href="/api/v1/openapi-agent.yaml">/api/v1/openapi-agent.yaml</a>, or through <code>playdocarr mcp</code> for a desktop app. How to connect one: <a href="#/settings?a=s-access">Settings → Agents &amp; access</a>.</div></div></details>`;
  h += `<div class="mut small">Version ${esc(hv.version || '?')} · tools: ${(hv.tools || []).map(t => esc(t.name) + (t.found ? ' ' + esc(t.version || '') : ' (missing)')).join(', ') || '—'}</div>`;
  v.innerHTML = h;
};

bootSession().then(loadBase).then(route).then(() => { booted = true; });
