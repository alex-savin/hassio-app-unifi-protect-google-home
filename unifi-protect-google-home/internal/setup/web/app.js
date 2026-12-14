// Status page for the UniFi Protect → Google Home add-on.
//
// Plain browser JavaScript, no build step and no dependencies: the page is
// embedded in the Go binary and served through Home Assistant ingress, so
// every URL is relative to the ingress path.
'use strict';

(() => {
  const API = './api';
  const REFRESH_MS = 15000;
  const REFRESH_FAST_MS = 5000; // while waiting for the console or after a failure
  const THUMB_MS = 30000;
  const RESTART_TIMEOUT_MS = 120000;

  const $ = (id) => document.getElementById(id);
  const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

  // ---------------------------------------------------------------- icons

  const ICONS = {
    refresh: '<path d="M20 12a8 8 0 1 1-2.34-5.66"/><path d="M20 4v4.5h-4.5"/>',
    check: '<path d="m5 12.5 4.5 4.5L19 7.5"/>',
    'check-circle': '<circle cx="12" cy="12" r="9"/><path d="m8.2 12.4 2.6 2.6 5-5.2"/>',
    'alert-circle': '<circle cx="12" cy="12" r="9"/><path d="M12 7.6v5.2"/><path d="M12 16.3h.01"/>',
    'alert-triangle': '<path d="M10.3 4.1 2.8 17.2A2 2 0 0 0 4.5 20h15a2 2 0 0 0 1.7-2.8L13.7 4.1a2 2 0 0 0-3.4 0Z"/><path d="M12 9.5v4"/><path d="M12 16.8h.01"/>',
    info: '<circle cx="12" cy="12" r="9"/><path d="M12 11v5.2"/><path d="M12 7.7h.01"/>',
    server: '<rect x="3.5" y="4" width="17" height="7" rx="2"/><rect x="3.5" y="13" width="17" height="7" rx="2"/><path d="M7.5 7.5h.01M7.5 16.5h.01"/>',
    home: '<path d="M4 10.5 12 4l8 6.5"/><path d="M6 9v11h12V9"/><path d="M10 20v-5.5h4V20"/>',
    globe: '<circle cx="12" cy="12" r="9"/><path d="M3 12h18"/><path d="M12 3c2.5 2.6 3.8 5.6 3.8 9s-1.3 6.4-3.8 9c-2.5-2.6-3.8-5.6-3.8-9S9.5 5.6 12 3Z"/>',
    camera: '<rect x="2.5" y="6.5" width="13.5" height="11" rx="2.5"/><path d="m16 10.5 5.5-3v9l-5.5-3"/>',
    search: '<circle cx="11" cy="11" r="6.5"/><path d="m20 20-4.2-4.2"/>',
    copy: '<rect x="8.5" y="8.5" width="11.5" height="11.5" rx="2.5"/><path d="M15.5 8.5V6a2 2 0 0 0-2-2H6a2 2 0 0 0-2 2v7.5a2 2 0 0 0 2 2h2.5"/>',
    eye: '<path d="M2.5 12S6 5.5 12 5.5 21.5 12 21.5 12 18 18.5 12 18.5 2.5 12 2.5 12Z"/><circle cx="12" cy="12" r="3"/>',
    'eye-off': '<path d="m3.5 3.5 17 17"/><path d="M10.6 5.6a9.6 9.6 0 0 1 1.4-.1c6 0 9.5 6.5 9.5 6.5a17 17 0 0 1-2.8 3.6"/><path d="M6.6 6.7C4 8.4 2.5 12 2.5 12S6 18.5 12 18.5a9.3 9.3 0 0 0 5.3-1.6"/><path d="M9.9 9.9a3 3 0 0 0 4.2 4.2"/>',
    close: '<path d="M6.5 6.5 17.5 17.5M17.5 6.5 6.5 17.5"/>',
    radar: '<path d="M4.9 4.9a10 10 0 0 0 0 14.2"/><path d="M19.1 4.9a10 10 0 0 1 0 14.2"/><path d="M7.8 7.8a6 6 0 0 0 0 8.4"/><path d="M16.2 7.8a6 6 0 0 1 0 8.4"/><circle cx="12" cy="12" r="1.8"/>',
    router: '<rect x="3" y="13" width="18" height="7" rx="2"/><path d="M7 16.5h.01M10.5 16.5h.01"/><path d="M8.5 9.5a5 5 0 0 1 7 0"/><path d="M5.8 6.8a9 9 0 0 1 12.4 0"/>',
    chevron: '<path d="m6 9 6 6 6-6"/>',
  };

  function icon(name) {
    return `<svg class="icon" viewBox="0 0 24 24" aria-hidden="true">${ICONS[name] || ''}</svg>`;
  }

  function hydrateIcons(root) {
    root.querySelectorAll('i[data-icon]').forEach((el) => { el.outerHTML = icon(el.dataset.icon); });
  }

  // -------------------------------------------------------------- helpers

  function esc(s) {
    return String(s == null ? '' : s).replace(/[&<>"']/g, (c) => ({
      '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;',
    }[c]));
  }

  const plural = (n, word, many = `${word}s`) => `${n} ${n === 1 ? word : many}`;

  function joinAnd(items) {
    if (items.length < 2) return items[0] || '';
    return `${items.slice(0, -1).join(', ')} and ${items[items.length - 1]}`;
  }

  function nameList(cams, max = 3) {
    const names = cams.map((c) => c.name || c.id);
    if (names.length <= max) return joinAnd(names);
    return `${names.slice(0, max).join(', ')} and ${names.length - max} more`;
  }

  function resolution(w, h) {
    if (!h) return '';
    if (h >= 2160) return '4K';
    return `${h}p`;
  }

  function hostOf(u) {
    try { return new URL(u).host; } catch { return u; }
  }

  const trimSlash = (u) => String(u || '').replace(/\/+$/, '');

  // setHTML replaces an element's markup only when it changed, so a
  // periodic refresh does not steal focus or restart CSS transitions.
  function setHTML(el, html) {
    if (el._html === html) return;
    el._html = html;
    el.innerHTML = html;
  }

  function setBusy(btn, busy) {
    btn.classList.toggle('is-busy', busy);
    btn.disabled = busy;
  }

  // Turns Go network errors into a sentence, keeping the original for detail.
  function netReason(msg) {
    const m = String(msg || '');
    if (/no such host/i.test(m)) return "The hostname doesn't resolve";
    if (/x509|certificate/i.test(m)) return "The certificate isn't trusted";
    if (/connection refused/i.test(m)) return 'The connection was refused';
    if (/timeout|deadline exceeded/i.test(m)) return 'No answer before the timeout';
    if (/no route to host|network is unreachable|host is down/i.test(m)) return 'The host is unreachable';
    return '';
  }

  function connectError(msg) {
    const m = String(msg || 'Unknown error');
    if (/cloud \(SSO\)/i.test(m)) {
      return { title: "That's a Ubiquiti cloud account", detail: 'Protect only accepts local UniFi OS accounts. Create a local admin with access to Protect and sign in with it.' };
    }
    if (/credentials rejected|status 401|status 403/i.test(m)) {
      return { title: 'The console rejected the username or password', detail: m };
    }
    if (/x509|certificate/i.test(m)) {
      return { title: "The console's certificate couldn't be verified", detail: `Turn off certificate verification when you connect by IP address. (${m})` };
    }
    if (netReason(m)) {
      return { title: "Couldn't reach the console", detail: `${netReason(m)}. Check the address, and that Home Assistant can reach it. (${m})` };
    }
    return { title: "Couldn't connect", detail: m };
  }

  function alertHTML({ title, detail }, kind = 'error') {
    return `${icon(kind === 'error' ? 'alert-circle' : 'alert-triangle')}
      <div><div class="alert-title">${esc(title)}</div>${detail ? `<div class="alert-detail">${esc(detail)}</div>` : ''}</div>`;
  }

  // ------------------------------------------------------------------ API

  async function request(path, { method = 'GET', body } = {}) {
    const init = { method, cache: 'no-store', headers: {} };
    if (body !== undefined) {
      init.headers['Content-Type'] = 'application/json';
      init.body = JSON.stringify(body);
    }
    const r = await fetch(API + path, init);
    const text = await r.text();
    let data = null;
    try { data = text ? JSON.parse(text) : null; } catch { /* not JSON */ }
    if (!r.ok) {
      const err = new Error((data && data.error) || text.trim().slice(0, 200) || `HTTP ${r.status}`);
      err.status = r.status;
      throw err;
    }
    return data || {};
  }

  // ---------------------------------------------------------------- state

  const state = {
    status: null,
    lastOk: 0,
    failing: false,
    refreshTimer: 0,
    draft: new Map(),       // camera id → wanted "shared" value, only where it differs
    filter: 'all',
    query: '',
    publicCheck: { state: 'idle' },
    publicChecked: false,
    wsSaving: false,
    savingCams: false,
    restarting: false,
    setupKey: '',
  };

  const cams = () => (state.status && state.status.cameras) || [];
  const isShared = (c) => (state.draft.has(c.id) ? state.draft.get(c.id) : c.exposed);

  // -------------------------------------------------------------- refresh

  async function refresh() {
    clearTimeout(state.refreshTimer);
    if (state.restarting) return;
    try {
      state.status = await request('/status');
      state.lastOk = Date.now();
      state.failing = false;
      render();
    } catch {
      state.failing = true;
    }
    renderMeta();
    schedule();
  }

  function schedule() {
    clearTimeout(state.refreshTimer);
    if (state.restarting) return;
    const s = state.status;
    const waiting = s && s.setup_mode && s.notice && s.notice.kind === 'connecting';
    const delay = waiting || state.failing ? REFRESH_FAST_MS : REFRESH_MS;
    state.refreshTimer = setTimeout(() => (document.hidden ? schedule() : refresh()), delay);
  }

  function renderMeta() {
    const el = $('updated');
    if (state.failing) {
      el.textContent = 'Offline';
    } else if (state.lastOk) {
      const sec = Math.round((Date.now() - state.lastOk) / 1000);
      el.textContent = sec < 5 ? 'Updated just now'
        : sec < 60 ? `Updated ${sec} s ago`
          : `Updated ${Math.round(sec / 60)} min ago`;
    }
    $('connLost').hidden = !state.failing || state.restarting;
  }

  // --------------------------------------------------------------- render

  function render() {
    const s = state.status;
    $('loading').hidden = true;
    $('brandSub').textContent = s.version ? `Camera bridge · v${s.version}` : 'Camera bridge';
    if (s.setup_mode) {
      renderSetup(s);
    } else {
      renderDashboard(s);
    }
  }

  // ------------------------------------------------------------ setup view

  function renderSetup(s) {
    $('dashboard').hidden = true;
    $('setupView').hidden = false;
    $('savebar').hidden = true;

    const n = s.notice || { kind: 'unconfigured' };
    const key = JSON.stringify(n);
    if (key === state.setupKey) return;
    const kindChanged = !state.setupKey || JSON.parse(state.setupKey).kind !== n.kind;
    state.setupKey = key;

    const host = n.host ? `<code>${esc(n.host)}</code>` : 'your console';
    let intro;
    let inline = true;
    let step = 1;

    switch (n.kind) {
      case 'connecting': {
        inline = false;
        const reason = n.detail ? (netReason(n.detail) || n.detail) : '';
        intro = `
          <h2>Waiting for UniFi Protect</h2>
          <p>Your settings are saved. The bridge keeps trying to reach the console and starts as soon as it answers, for example once the console has finished booting.</p>
          <div class="waiting">
            <span class="spinner"></span>
            <div>
              <strong>Connecting to ${host}</strong>
              <p>${reason ? `Last attempt: ${esc(reason)}.` : 'First attempt…'}</p>
            </div>
          </div>
          <button type="button" class="btn btn-secondary" data-action="wizard">Change connection settings</button>`;
        break;
      }
      case 'auth':
        step = 2;
        intro = `
          <h2>Sign in to UniFi Protect again</h2>
          <p>The bridge stopped trying so that UniFi OS doesn't lock it out for repeated failed sign-ins.</p>
          <div class="alert alert-error" role="alert">${alertHTML({
            title: `${n.host || 'The console'} rejected the username or password`,
            detail: 'Enter the account again, or a different local account.',
          })}</div>`;
        break;
      case 'cloud_account':
        step = 2;
        intro = `
          <h2>Use a local UniFi OS account</h2>
          <p>The bridge needs an account that Protect's API accepts.</p>
          <div class="alert alert-error" role="alert">${alertHTML({
            title: 'The saved account is a Ubiquiti cloud (SSO) account',
            detail: 'Protect only accepts local accounts. Create a local admin in UniFi OS with access to Protect, then sign in with it here.',
          })}</div>`;
        break;
      case 'config':
        inline = false;
        intro = `
          <h2>One more setting is needed</h2>
          <p>The add-on can't start until this is fixed in its <strong>Configuration</strong> tab. Restart the add-on afterwards.</p>
          <div class="alert alert-warn" role="alert">${alertHTML({ title: n.detail || 'The configuration is incomplete' }, 'warn')}</div>
          <button type="button" class="btn btn-secondary" data-action="wizard">Change UniFi console</button>`;
        break;
      default:
        intro = `
          <h2>Connect your cameras to Google Home</h2>
          <p>Start by connecting the bridge to your UniFi console.</p>
          <ol class="journey">
            <li><span class="journey-num">1</span><div><strong>Connect your UniFi console</strong><span>Find it on your network and sign in with a local account.</span></div></li>
            <li><span class="journey-num">2</span><div><strong>Choose cameras</strong><span>Pick which cameras Google Home can show.</span></div></li>
            <li><span class="journey-num">3</span><div><strong>Link Google Home</strong><span>In the Google Home app, add your integration and enter the consent password.</span></div></li>
          </ol>`;
    }

    $('setupIntro').innerHTML = intro;
    $('wizardInline').hidden = !inline;
    if (inline) {
      if ($('wizardDialog').open) $('wizardDialog').close();
      $('wizardInline').append($('wizard'));
    } else {
      $('wizardDialog').append($('wizard'));
    }
    if (kindChanged) resetWizard({ host: n.host || '', step });
  }

  // ------------------------------------------------------------- dashboard

  function renderDashboard(s) {
    $('setupView').hidden = true;
    $('dashboard').hidden = false;
    state.setupKey = '';
    if ($('wizard').parentElement !== $('wizardDialog')) $('wizardDialog').append($('wizard'));

    renderHealth(s);
    renderTiles(s);
    renderCameras();
    renderSettings(s);
    renderConsole(s);
    renderDetails(s);

    if (!state.publicChecked && s.bridge && s.bridge.public_url_set) {
      state.publicChecked = true;
      checkPublic();
    }
  }

  function computeIssues(s) {
    const u = s.unifi || {};
    const g = s.google || {};
    const b = s.bridge || {};
    const list = cams();
    const out = [];

    if (!u.connected) {
      out.push({
        level: 'error',
        title: 'Not connected to UniFi Protect',
        text: `The bridge can't reach ${u.host ? `<code>${esc(u.host)}</code>` : 'the console'} and keeps retrying. Check that the console is online and the account still works.`,
        action: { id: 'wizard', label: 'Change console' },
      });
    }
    if (!b.public_url_set) {
      out.push({
        level: 'error',
        title: 'Public URL not set',
        text: 'Google can\'t reach the bridge. In the Configuration tab, set <code>bridge.public_base_url</code> to the HTTPS address of your reverse proxy.',
      });
    } else if (state.publicCheck.state === 'fail') {
      const pc = state.publicCheck;
      const reason = netReason(pc.error);
      out.push({
        level: 'warn',
        title: "The public URL didn't answer",
        text: `${esc(reason ? `${reason} (${pc.error})` : pc.error)}. Google needs to reach ${pc.url ? `<code>${esc(hostOf(pc.url))}</code>` : 'it'}. This check runs from Home Assistant: if the URL works from outside your network, your router may not support NAT loopback and you can ignore this.`,
        action: { id: 'check-public', label: 'Check again' },
      });
    }
    if (!g.oauth_configured) {
      out.push({
        level: 'error',
        title: "Google account linking isn't set up",
        text: 'In the Configuration tab, set <code>google.oauth_client_id</code> and <code>google.oauth_client_secret</code> to the values you chose in the Google Home Developer Console.',
      });
    }
    if (g.project_id_mismatch) {
      out.push({
        level: 'error',
        title: "Project ID doesn't match the service account",
        text: `<code>google.project_id</code> is <code>${esc(g.project_id)}</code>, but the service account belongs to another project. Google rejects device updates until they match.`,
      });
    } else if (g.homegraph_enabled && !g.homegraph_configured) {
      out.push({
        level: 'warn',
        title: 'No service account',
        text: 'Without it, camera changes reach Google only when you say "Hey Google, sync my devices". Paste the key JSON into <code>google.service_account_json</code>.',
      });
    }
    const noRTSP = list.filter((c) => c.exposed && !c.streamable);
    if (noRTSP.length) {
      out.push({
        level: 'warn',
        title: `RTSP is off for ${esc(nameList(noRTSP))}`,
        text: `Google Home lists ${noRTSP.length === 1 ? 'it' : 'them'} but can't play the video. In Protect, open the camera's Settings → Advanced and turn on RTSP.`,
      });
    }
    const offline = list.filter((c) => c.exposed && !c.online);
    if (offline.length) {
      out.push({
        level: 'info',
        title: `${offline.length === 1 ? 'A camera is' : `${offline.length} cameras are`} offline: ${esc(nameList(offline))}`,
        text: 'They come back in Google Home by themselves when Protect sees them again.',
      });
    }
    return out;
  }

  function renderHealth(s) {
    const issues = computeIssues(s);
    const list = cams();
    const shared = list.filter((c) => c.exposed).length;
    const serious = issues.filter((i) => i.level !== 'info');
    const hasError = serious.some((i) => i.level === 'error');

    let cls = 'is-ok';
    let ic = 'check-circle';
    let title = 'Everything is working';
    let sub = list.length
      ? `${shared} of ${plural(list.length, 'camera')} ${shared === 1 ? 'is' : 'are'} shared with Google Home.`
      : 'Connected and ready.';
    if (serious.length) {
      cls = hasError ? 'is-error' : 'is-warn';
      ic = hasError ? 'alert-circle' : 'alert-triangle';
      title = serious.length === 1 ? '1 thing needs your attention' : `${serious.length} things need your attention`;
      sub = hasError
        ? 'Google Home may not be able to show your cameras until this is fixed.'
        : 'The bridge is running, but not everything is set up.';
    }

    const items = issues.map((i) => `
      <li class="issue issue-${i.level}">
        ${icon(i.level === 'error' ? 'alert-circle' : i.level === 'warn' ? 'alert-triangle' : 'info')}
        <div class="issue-body">
          <div class="issue-title">${i.title}</div>
          <div class="issue-text">${i.text}</div>
        </div>
        ${i.action ? `<button type="button" class="btn btn-secondary btn-sm" data-action="${i.action.id}">${i.action.label}</button>` : ''}
      </li>`).join('');

    const el = $('health');
    el.className = `health ${cls}`;
    setHTML(el, `
      <div class="health-main">
        <span class="health-icon">${icon(ic)}</span>
        <div><h2>${title}</h2><p class="health-sub">${sub}</p></div>
      </div>
      ${items ? `<ul class="issues">${items}</ul>` : ''}`);
  }

  function tile({ ic, title, status, lines, action }) {
    return `
      <article class="tile">
        <div class="tile-head"><span class="tile-icon">${icon(ic)}</span><span class="tile-title">${title}</span></div>
        <span class="status status-${status[0]}">${esc(status[1])}</span>
        <div class="tile-lines">${lines.filter(Boolean).map((l) => `<span>${l}</span>`).join('')}</div>
        ${action ? `<div class="tile-foot"><button type="button" class="btn btn-text btn-sm" data-action="${action.id}">${action.label}</button></div>` : ''}
      </article>`;
  }

  function renderTiles(s) {
    const u = s.unifi || {};
    const g = s.google || {};
    const b = s.bridge || {};
    const list = cams();
    const pc = state.publicCheck;

    let gStatus = ['ok', 'Ready'];
    if (g.project_id_mismatch) gStatus = ['error', 'Project mismatch'];
    else if (!g.oauth_configured) gStatus = ['error', 'Linking not set up'];
    else if (g.homegraph_enabled && !g.homegraph_configured) gStatus = ['warn', 'No service account'];

    let pStatus;
    if (!b.public_url_set) pStatus = ['error', 'Not set'];
    else if (pc.state === 'ok') pStatus = ['ok', 'Reachable'];
    else if (pc.state === 'fail') pStatus = ['warn', "Didn't answer"];
    else pStatus = ['busy', 'Checking…'];

    const shared = list.filter((c) => c.exposed).length;
    const offline = list.filter((c) => !c.online).length;

    setHTML($('tiles'), [
      tile({
        ic: 'server',
        title: 'UniFi Protect',
        status: u.connected ? ['ok', 'Connected'] : ['error', 'Disconnected'],
        lines: [u.host ? `<code>${esc(u.host)}</code>` : 'No console set', u.nvr_version ? `Protect ${esc(u.nvr_version)}` : ''],
        action: { id: 'wizard', label: 'Change console' },
      }),
      tile({
        ic: 'home',
        title: 'Google Home',
        status: gStatus,
        lines: [
          g.project_id ? `Project <code>${esc(g.project_id)}</code>` : 'No project ID',
          !g.homegraph_enabled ? 'Automatic sync is off'
            : b.sync_state_known ? 'Device list sent to Google' : 'Device list not sent yet',
        ],
      }),
      tile({
        ic: 'globe',
        title: 'Public access',
        status: pStatus,
        lines: [
          b.public_base_url ? `<code>${esc(hostOf(b.public_base_url))}</code>` : 'bridge.public_base_url is empty',
          pc.state === 'ok' ? `Answered in ${pc.ms} ms` : '',
          pc.state === 'fail' ? esc(netReason(pc.error) || pc.error) : '',
        ],
        action: b.public_url_set && pc.state !== 'checking' ? { id: 'check-public', label: 'Check again' } : null,
      }),
      tile({
        ic: 'camera',
        title: 'Cameras',
        status: list.length ? ['ok', `${shared} in Google Home`] : ['warn', 'None found'],
        lines: [`${plural(list.length, 'camera')} in Protect`, offline ? `${offline} offline` : list.length ? 'All online' : ''],
      }),
    ].join(''));
  }

  // --------------------------------------------------------------- cameras

  const camEls = new Map();

  function sortedCams() {
    return [...cams()].sort((a, b) => (a.name || '').localeCompare(b.name || '', undefined, { numeric: true, sensitivity: 'base' }));
  }

  function matchesFilter(c) {
    switch (state.filter) {
      case 'shared': return isShared(c);
      case 'hidden': return !isShared(c);
      case 'offline': return !c.online;
      default: return true;
    }
  }

  function renderCameras() {
    const list = sortedCams();
    const byId = new Map(list.map((c) => [c.id, c]));

    // Forget drafts that the server state has caught up with.
    for (const [id, want] of state.draft) {
      const c = byId.get(id);
      if (!c || c.exposed === want) state.draft.delete(id);
    }

    const counts = {
      all: list.length,
      shared: list.filter(isShared).length,
      hidden: list.filter((c) => !isShared(c)).length,
      offline: list.filter((c) => !c.online).length,
    };
    if ((state.filter === 'offline' || state.filter === 'hidden') && counts[state.filter] === 0) state.filter = 'all';
    document.querySelectorAll('#camFilters .chip').forEach((chip) => {
      const f = chip.dataset.filter;
      chip.querySelector('.chip-count').textContent = counts[f];
      chip.setAttribute('aria-pressed', String(state.filter === f));
      chip.hidden = (f === 'offline' || f === 'hidden') && counts[f] === 0;
    });
    $('camSearchWrap').hidden = list.length <= 6;
    $('shareAllBtn').disabled = counts.hidden === 0;
    $('hideAllBtn').disabled = counts.shared === 0;

    for (const c of list) {
      let el = camEls.get(c.id);
      if (!el) {
        el = createCamCard(c.id);
        camEls.set(c.id, el);
      }
      updateCamCard(el, c);
    }
    for (const [id, el] of camEls) {
      if (!byId.has(id)) {
        el.remove();
        camEls.delete(id);
      }
    }

    const q = state.query.trim().toLowerCase();
    const visible = list
      .filter((c) => matchesFilter(c) && (!q || `${c.name} ${c.model}`.toLowerCase().includes(q)))
      .map((c) => camEls.get(c.id));
    const grid = $('camGrid');
    const kids = grid.children;
    if (visible.length !== kids.length || visible.some((el, i) => kids[i] !== el)) grid.replaceChildren(...visible);

    const empty = $('camEmpty');
    empty.hidden = visible.length > 0;
    if (!list.length) {
      setHTML(empty, '<strong>No cameras found</strong>Make sure the UniFi account can view every camera in Protect.');
    } else if (!visible.length) {
      setHTML(empty, '<strong>No cameras match</strong>Try another filter or search.');
    }

    renderSavebar();
  }

  function createCamCard(id) {
    const el = document.createElement('article');
    el.className = 'cam';
    el.dataset.id = id;
    el.innerHTML = `
      <div class="cam-thumb">
        <img alt="" decoding="async">
        <div class="cam-thumb-fallback">${icon('camera')}</div>
        <div class="cam-badges">
          <span class="cam-pill"><span class="dot"></span><span class="cam-state"></span></span>
          <span class="cam-pill cam-doorbell" hidden>Doorbell</span>
        </div>
      </div>
      <div class="cam-body">
        <h3 class="cam-name"></h3>
        <p class="cam-meta"></p>
        <div class="cam-notes"></div>
      </div>
      <label class="cam-share">
        <span><span class="wide-only">Show in </span>Google Home</span>
        <span class="switch"><input type="checkbox" role="switch"><span class="switch-track"></span></span>
      </label>`;
    const input = el.querySelector('input');
    input.addEventListener('change', () => {
      const c = cams().find((x) => x.id === id);
      if (!c) return;
      if (input.checked === c.exposed) state.draft.delete(id);
      else state.draft.set(id, input.checked);
      renderCameras();
    });
    return el;
  }

  function updateCamCard(el, c) {
    const shared = isShared(c);
    const dirty = state.draft.has(c.id);
    el.classList.toggle('is-shared', shared);
    el.classList.toggle('is-offline', !c.online);
    el.classList.toggle('is-dirty', dirty);

    const name = c.name || c.id;
    const nameEl = el.querySelector('.cam-name');
    nameEl.textContent = name;
    nameEl.title = name;
    el.querySelector('.cam-state').textContent = c.online ? 'Online' : 'Offline';
    el.querySelector('.cam-doorbell').hidden = !c.doorbell;

    const meta = el.querySelector('.cam-meta');
    meta.textContent = [c.model, c.streamable ? resolution(c.width, c.height) : ''].filter(Boolean).join(' · ');
    meta.title = c.streamable && c.width ? `Streams the ${c.channel} channel, ${c.width}×${c.height}` : '';

    const notes = [];
    if (!c.streamable) {
      notes.push(`<p class="cam-note cam-note-warn">${icon('alert-triangle')}<span>RTSP is off in Protect, so Google can't play this camera.</span></p>`);
    }
    if (dirty) {
      notes.push(`<p class="cam-note cam-note-accent">${icon('info')}<span>${shared ? 'Added to' : 'Removed from'} Google Home when you save.</span></p>`);
    }
    setHTML(el.querySelector('.cam-notes'), notes.join(''));

    const input = el.querySelector('input');
    if (input.checked !== shared) input.checked = shared;
    input.setAttribute('aria-label', `Show ${name} in Google Home`);

    updateThumb(el, c);
  }

  // Thumbnails are swapped in only once the new image has loaded, so a
  // refresh never blanks a card. An offline camera is tried once.
  function updateThumb(el, c) {
    if (!c.online && el._thumb) return;
    const url = `${API}/cameras/${encodeURIComponent(c.id)}/snapshot?t=${Math.floor(Date.now() / THUMB_MS)}`;
    if (el._thumb === url) return;
    el._thumb = url;
    const img = new Image();
    img.onload = () => {
      if (el._thumb !== url) return;
      el.querySelector('.cam-thumb img').src = url;
      el.classList.add('has-thumb');
    };
    img.src = url;
  }

  function bulkShare(shared) {
    const q = state.query.trim().toLowerCase();
    for (const c of cams()) {
      if (!matchesFilter(c) || (q && !`${c.name} ${c.model}`.toLowerCase().includes(q))) continue;
      if (c.exposed === shared) state.draft.delete(c.id);
      else state.draft.set(c.id, shared);
    }
    renderCameras();
  }

  function renderSavebar() {
    const bar = $('savebar');
    const n = state.draft.size;
    if (!n || !state.status || state.status.setup_mode) {
      bar.hidden = true;
      return;
    }
    bar.hidden = false;
    const blocked = cams().filter(isShared).length === 0;
    $('saveCount').textContent = `${plural(n, 'unsaved change')}`;
    $('saveHint').textContent = blocked
      ? 'Keep at least one camera in Google Home. To remove them all, unlink the bridge in the Google Home app.'
      : 'Google Home updates right away. No restart needed.';
    $('saveHint').parentElement.classList.toggle('is-blocked', blocked);
    if (!state.savingCams) $('saveCamsBtn').disabled = blocked;
  }

  async function saveCameras() {
    const list = cams();
    const ids = list.filter(isShared).map((c) => c.id);
    if (!ids.length || state.savingCams) return;
    state.savingCams = true;
    setBusy($('saveCamsBtn'), true);
    try {
      const j = await request('/cameras', { method: 'POST', body: { exposed_camera_ids: ids } });
      if (!j.ok) throw new Error(j.error || 'save failed');
      for (const c of list) c.exposed = isShared(c);
      state.draft.clear();
      const g = state.status.google || {};
      toast(g.homegraph_configured
        ? 'Saved. Google Home is updating.'
        : 'Saved. Say "Hey Google, sync my devices" to update Google Home.');
      renderDashboard(state.status);
      setTimeout(refresh, 800);
    } catch (e) {
      toast(`Couldn't save: ${e.message}`, 'error');
    } finally {
      state.savingCams = false;
      setBusy($('saveCamsBtn'), false);
      renderSavebar();
    }
  }

  // -------------------------------------------------------------- settings

  const QUALITY = { high: 'High', medium: 'Medium', low: 'Low' };
  const WS_LABEL = { off: 'Off', interesting: 'Key events', all: 'Everything' };

  function renderSettings(s) {
    const b = s.bridge || {};
    $('qualityValue').textContent = QUALITY[b.stream_quality] || QUALITY.high;
    if (!state.wsSaving) setWSRadio(b.ws_event_log || 'interesting');
  }

  function setWSRadio(v) {
    document.querySelectorAll('#wsLog input').forEach((r) => { r.checked = r.value === v; });
  }

  async function saveWSLog(v) {
    const b = state.status.bridge || (state.status.bridge = {});
    const prev = b.ws_event_log || 'interesting';
    state.wsSaving = true;
    $('wsLog').classList.add('is-busy');
    try {
      const j = await request('/log-settings', { method: 'POST', body: { ws_event_log: v } });
      if (!j.ok) throw new Error(j.error || 'save failed');
      b.ws_event_log = j.ws_event_log || v;
      toast(`Protect event log: ${WS_LABEL[b.ws_event_log]}`);
    } catch (e) {
      setWSRadio(prev);
      toast(`Couldn't change the event log: ${e.message}`, 'error');
    } finally {
      state.wsSaving = false;
      $('wsLog').classList.remove('is-busy');
    }
  }

  function renderConsole(s) {
    const b = s.bridge || {};
    const g = s.google || {};
    if (!b.public_base_url) {
      setHTML($('consoleValues'), '<p class="copy-note">Set <code>bridge.public_base_url</code> in the Configuration tab to see the URLs to paste into Google.</p>');
      return;
    }
    const base = trimSlash(b.public_base_url);
    const rows = [
      ['Fulfillment URL', `${base}/smarthome`],
      ['Authorization URL', `${base}/oauth/authorize`],
      ['Token URL', `${base}/oauth/token`],
      ['Client ID', g.oauth_client_id || ''],
    ];
    setHTML($('consoleValues'), `<div class="copy-list">${rows.map(([label, value]) => `
      <div class="copy-row">
        <span class="copy-label">${esc(label)}</span>
        ${value ? `
          <div class="copy-field">
            <code title="${esc(value)}">${esc(value)}</code>
            <button type="button" class="icon-btn" data-action="copy" data-value="${esc(value)}" title="Copy" aria-label="Copy ${esc(label)}">${icon('copy')}</button>
          </div>` : '<div class="copy-field is-missing"><code>Not set</code></div>'}
      </div>`).join('')}</div>`);
  }

  function renderDetails(s) {
    const u = s.unifi || {};
    const g = s.google || {};
    const b = s.bridge || {};
    const code = (v) => (v ? `<code>${esc(v)}</code>` : '');
    const rows = [
      ['Add-on version', esc(s.version || '')],
      ['UniFi console', code(u.host)],
      ['NVR MAC address', code(u.nvr_mac)],
      ['Protect version', esc(u.nvr_version || '')],
      ['Agent user ID', code(b.agent_user_id)],
      ['Listen address', code(b.listen_addr)],
      ['Google project ID', code(g.project_id)],
      ['Service account', code(g.service_account_email)],
      ['Automatic sync (HomeGraph)', g.homegraph_enabled ? (g.homegraph_configured ? 'On' : 'On, but no service account') : 'Off'],
      ['Device list fingerprint', b.sync_state_known
        ? `${code(`${(b.sync_fingerprint || '').slice(0, 12)}…`)} · sent to Google`
        : 'Not sent to Google yet'],
    ];
    setHTML($('techList'), rows.filter((r) => r[1]).map(([k, v]) => `<dt>${esc(k)}</dt><dd>${v}</dd>`).join(''));
  }

  // ---------------------------------------------------------- public check

  async function checkPublic() {
    if (state.publicCheck.state === 'checking') return;
    state.publicCheck = { state: 'checking' };
    const rerender = () => {
      if (state.status && !state.status.setup_mode) {
        renderHealth(state.status);
        renderTiles(state.status);
      }
    };
    rerender();
    try {
      const j = await request('/public-check');
      state.publicCheck = j.ok
        ? { state: 'ok', ms: j.latency_ms, url: j.url }
        : { state: 'fail', error: j.error || 'No answer', url: j.url };
    } catch (e) {
      state.publicCheck = { state: 'fail', error: e.message };
    }
    rerender();
  }

  // ---------------------------------------------------------------- wizard

  const wiz = { step: 1 };

  function resetWizard({ host = '', step = 1 } = {}) {
    $('host').value = host;
    $('username').value = '';
    $('password').value = '';
    $('password').type = 'password';
    $('verifyTLS').checked = false;
    $('devices').innerHTML = '';
    $('scanStatus').textContent = '';
    ['hostField', 'userField', 'passField'].forEach((f) => fieldError(f, ''));
    $('testError').hidden = true;
    $('saveError').hidden = true;
    syncVerify();
    showStep(host ? step : 1, false);
  }

  function showStep(n, focus = true) {
    wiz.step = n;
    document.querySelectorAll('#wizard .step').forEach((f) => { f.hidden = Number(f.dataset.step) !== n; });
    document.querySelectorAll('#steps li').forEach((li) => {
      const k = Number(li.dataset.step);
      li.classList.toggle('is-active', k === n);
      li.classList.toggle('is-done', k < n);
      li.querySelector('.step-dot').innerHTML = k < n ? icon('check') : String(k);
      if (k === n) li.setAttribute('aria-current', 'step');
      else li.removeAttribute('aria-current');
    });
    if (!focus) return;
    if (n === 1) $('host').focus();
    if (n === 2) ($('username').value ? $('password') : $('username')).focus();
    if (n === 3) $('saveBtn').focus();
  }

  function fieldError(fieldId, msg) {
    const f = $(fieldId);
    const e = f.querySelector('.field-error');
    f.classList.toggle('has-error', !!msg);
    e.textContent = msg;
    e.hidden = !msg;
    f.querySelector('input').setAttribute('aria-invalid', String(!!msg));
  }

  // Accepts a pasted URL ("https://192.168.1.1/protect") as well as a bare host.
  function normalizeHost(v) {
    return v.trim().replace(/^[a-z]+:\/\//i, '').replace(/\/.*$/, '');
  }

  function isDirectConnect(host) {
    return /\.ui\.direct$/i.test(host.replace(/:\d+$/, ''));
  }

  function syncVerify() {
    const dc = isDirectConnect(normalizeHost($('host').value));
    const box = $('verifyTLS');
    if (dc) box.checked = true;
    box.disabled = dc;
    $('verifyHint').textContent = dc
      ? 'Always on for DirectConnect hostnames: they have a trusted certificate.'
      : "Leave off for an IP address: consoles use a self-signed certificate.";
  }

  function syncDeviceSelection() {
    const host = normalizeHost($('host').value);
    document.querySelectorAll('#devices .device').forEach((d) => {
      d.setAttribute('aria-checked', String(d.dataset.ip === host));
    });
  }

  async function scan() {
    const btn = $('scanBtn');
    setBusy(btn, true);
    $('scanStatus').textContent = 'Scanning for about 5 seconds…';
    try {
      const j = await request('/discover');
      const devs = j.devices || [];
      $('devices').innerHTML = devs.map((d) => `
        <button type="button" class="device" role="radio" aria-checked="false" data-ip="${esc(d.source_ip)}">
          <span class="device-icon">${icon('router')}</span>
          <span class="device-body">
            <span class="device-name">${esc(d.product_name || d.platform || d.model || 'UniFi device')}</span>
            <span class="device-meta">${esc([d.source_ip, d.hostname, d.version || d.fw_version].filter(Boolean).join(' · '))}</span>
          </span>
          <span class="device-check">${icon('check-circle')}</span>
        </button>`).join('');
      syncDeviceSelection();
      $('scanStatus').textContent = devs.length
        ? `Found ${plural(devs.length, 'device')}. Pick your console, or type its address.`
        : "Nothing answered. Discovery can't always reach the add-on's network, so type the address below.";
    } catch (e) {
      $('scanStatus').textContent = `The scan failed: ${e.message}`;
    } finally {
      setBusy(btn, false);
    }
  }

  function credentials() {
    return {
      host: normalizeHost($('host').value),
      username: $('username').value.trim(),
      password: $('password').value,
      verify_tls: $('verifyTLS').checked,
    };
  }

  async function testConnection() {
    const c = credentials();
    fieldError('userField', c.username ? '' : 'Enter the username.');
    fieldError('passField', c.password ? '' : 'Enter the password.');
    if (!c.username) { $('username').focus(); return; }
    if (!c.password) { $('password').focus(); return; }

    const btn = $('testBtn');
    const errEl = $('testError');
    errEl.hidden = true;
    setBusy(btn, true);
    try {
      const j = await request('/validate', { method: 'POST', body: c });
      if (!j.ok) throw new Error(j.error || 'unknown error');
      $('testResult').innerHTML = `
        <span class="health-icon">${icon('check-circle')}</span>
        <div>
          <strong>Connected${j.nvr_version ? ` to Protect ${esc(j.nvr_version)}` : ''}</strong>
          <span>${plural(j.cameras || 0, 'camera')} found${j.nvr_mac ? ` · NVR ${esc(j.nvr_mac)}` : ''}</span>
        </div>`;
      showStep(3);
    } catch (e) {
      errEl.innerHTML = alertHTML(connectError(e.message));
      errEl.hidden = false;
    } finally {
      setBusy(btn, false);
    }
  }

  async function saveConnection() {
    const btn = $('saveBtn');
    const errEl = $('saveError');
    errEl.hidden = true;
    setBusy(btn, true);
    try {
      const j = await request('/save', { method: 'POST', body: { ...credentials(), restart: true } });
      if (!j.ok) throw new Error(j.error || 'save failed');
      waitForRestart();
    } catch (e) {
      // The restart can cut the connection before the answer arrives: a
      // network error, or a gateway error from ingress, means it started.
      if (e instanceof TypeError || [502, 503, 504].includes(e.status)) {
        waitForRestart();
        return;
      }
      errEl.innerHTML = alertHTML(connectError(e.message));
      errEl.hidden = false;
      setBusy(btn, false);
    }
  }

  function openWizard() {
    const s = state.status || {};
    const host = (s.unifi && s.unifi.host) || (s.notice && s.notice.host) || '';
    if ($('wizard').parentElement !== $('wizardDialog')) $('wizardDialog').append($('wizard'));
    resetWizard({ host, step: 1 });
    $('wizardDialog').showModal();
    $('host').focus();
  }

  // --------------------------------------------------------------- restart

  async function waitForRestart() {
    state.restarting = true;
    state.draft.clear();
    clearTimeout(state.refreshTimer);
    if ($('wizardDialog').open) $('wizardDialog').close();
    $('savebar').hidden = true;
    $('connLost').hidden = true;
    $('restartOverlay').hidden = false;

    const start = Date.now();
    let wentDown = false;
    await sleep(2500);
    while (Date.now() - start < RESTART_TIMEOUT_MS) {
      try {
        const r = await fetch(`${API}/status`, { cache: 'no-store' });
        if (r.ok && (wentDown || Date.now() - start > 20000)) break;
        if (!r.ok) wentDown = true;
      } catch {
        wentDown = true;
      }
      await sleep(2000);
    }
    window.location.reload();
  }

  // ---------------------------------------------------------------- toasts

  function toast(msg, kind = 'ok') {
    const el = document.createElement('div');
    el.className = `toast toast-${kind}`;
    el.innerHTML = `${icon(kind === 'error' ? 'alert-circle' : 'check-circle')}<span></span>`;
    el.querySelector('span').textContent = msg;
    $('toasts').append(el);
    setTimeout(() => {
      el.classList.add('is-leaving');
      setTimeout(() => el.remove(), 250);
    }, kind === 'error' ? 6000 : 3200);
  }

  async function copyText(text) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // The ingress frame may not be allowed to use the clipboard API.
      const ta = document.createElement('textarea');
      ta.value = text;
      ta.setAttribute('readonly', '');
      ta.style.cssText = 'position:fixed;opacity:0;pointer-events:none';
      document.body.append(ta);
      ta.select();
      let ok = false;
      try { ok = document.execCommand('copy'); } catch { ok = false; }
      ta.remove();
      return ok;
    }
  }

  // ---------------------------------------------------------------- wiring

  function wire() {
    document.addEventListener('click', (e) => {
      const t = e.target.closest('[data-action]');
      if (!t) return;
      switch (t.dataset.action) {
        case 'wizard': openWizard(); break;
        case 'check-public': checkPublic(); break;
        case 'copy':
          copyText(t.dataset.value).then((ok) => toast(
            ok ? 'Copied to clipboard' : "Couldn't copy. Select the text instead.",
            ok ? 'ok' : 'error',
          ));
          break;
        default:
      }
    });

    $('refreshBtn').addEventListener('click', async () => {
      const btn = $('refreshBtn');
      btn.classList.add('is-spinning');
      await Promise.all([refresh(), sleep(400)]);
      btn.classList.remove('is-spinning');
    });

    $('camFilters').addEventListener('click', (e) => {
      const chip = e.target.closest('.chip');
      if (!chip) return;
      state.filter = chip.dataset.filter;
      renderCameras();
    });
    $('camSearch').addEventListener('input', (e) => {
      state.query = e.target.value;
      renderCameras();
    });
    $('shareAllBtn').addEventListener('click', () => bulkShare(true));
    $('hideAllBtn').addEventListener('click', () => bulkShare(false));
    $('discardBtn').addEventListener('click', () => {
      state.draft.clear();
      renderCameras();
    });
    $('saveCamsBtn').addEventListener('click', saveCameras);

    $('wsLog').addEventListener('change', (e) => {
      if (e.target.name === 'wslog') saveWSLog(e.target.value);
    });

    // Wizard
    $('scanBtn').addEventListener('click', scan);
    $('devices').addEventListener('click', (e) => {
      const d = e.target.closest('.device');
      if (!d) return;
      $('host').value = d.dataset.ip;
      fieldError('hostField', '');
      syncDeviceSelection();
      syncVerify();
    });
    $('host').addEventListener('input', () => {
      fieldError('hostField', '');
      syncDeviceSelection();
      syncVerify();
    });
    $('username').addEventListener('input', () => fieldError('userField', ''));
    $('password').addEventListener('input', () => fieldError('passField', ''));
    $('pwToggle').addEventListener('click', () => {
      const pw = $('password');
      const show = pw.type === 'password';
      pw.type = show ? 'text' : 'password';
      const btn = $('pwToggle');
      btn.setAttribute('aria-pressed', String(show));
      btn.setAttribute('aria-label', show ? 'Hide password' : 'Show password');
      btn.innerHTML = icon(show ? 'eye-off' : 'eye');
    });
    $('step1').addEventListener('submit', (e) => {
      e.preventDefault();
      const host = normalizeHost($('host').value);
      if (!host) {
        fieldError('hostField', "Enter your console's address, or scan and pick it.");
        $('host').focus();
        return;
      }
      $('host').value = host;
      showStep(2);
    });
    $('step2').addEventListener('submit', (e) => {
      e.preventDefault();
      testConnection();
    });
    $('step3').addEventListener('submit', (e) => {
      e.preventDefault();
      saveConnection();
    });
    document.querySelectorAll('#wizard [data-back]').forEach((b) => {
      b.addEventListener('click', () => showStep(Math.max(1, wiz.step - 1)));
    });
    $('wizardClose').addEventListener('click', () => $('wizardDialog').close());
    $('wizardDialog').addEventListener('click', (e) => {
      if (e.target === $('wizardDialog')) $('wizardDialog').close(); // backdrop
    });

    document.addEventListener('visibilitychange', () => {
      if (!document.hidden && Date.now() - state.lastOk > 5000) refresh();
    });
    window.addEventListener('beforeunload', (e) => {
      if (state.draft.size && !state.restarting) {
        e.preventDefault();
        e.returnValue = '';
      }
    });
    setInterval(renderMeta, 5000);
  }

  hydrateIcons(document);
  wire();
  refresh();
})();
