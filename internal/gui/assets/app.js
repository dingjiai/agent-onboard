(() => {
  const isNative = Boolean(window.chrome && window.chrome.webview);
  const postNative = (msg) => { if (isNative) window.chrome.webview.postMessage(msg); };
  const $ = (id) => document.getElementById(id);

  const I18N = window.AO_I18N;
  let locale = (document.documentElement.dataset.aoLocale || document.documentElement.lang) === 'en' ? 'en' : 'zh-CN';
  const t = (key, vars) => {
    const dict = I18N[locale] || I18N['zh-CN'];
    let s = dict[key] ?? I18N['zh-CN'][key] ?? key;
    if (vars) {
      for (const [k, v] of Object.entries(vars)) {
        s = s.replaceAll(`{${k}}`, v == null ? '' : String(v));
      }
    }
    return s;
  };
  const tOrEmpty = (key) => { const s = t(key); return s === key ? '' : s; };
  const applyStaticI18n = () => {
    document.documentElement.lang = locale;
    document.documentElement.dataset.aoLocale = locale;
    document.querySelectorAll('[data-i18n]').forEach((el) => { el.textContent = t(el.dataset.i18n); });
    document.querySelectorAll('[data-i18n-title]').forEach((el) => { el.title = t(el.dataset.i18nTitle); });
    document.querySelectorAll('[data-i18n-aria]').forEach((el) => { el.setAttribute('aria-label', t(el.dataset.i18nAria)); });
    document.querySelectorAll('[data-i18n-placeholder]').forEach((el) => { el.placeholder = t(el.dataset.i18nPlaceholder); });
  };
  applyStaticI18n();

  const state = {
    activeGroup: '',
    activeTargetByGroup: {},
    authTabByScope: {},
    prevCredStateByScope: {},
    activeCompDetail: null,
    lastInspectAt: 0,
    view: 'main',
    busy: false,
    summary: null,
    dirty: false,
    saveJustDone: false,
    keyRevealed: false,
    keyFromVault: false,
    keyMaskedSaved: false,
    advMode: 'apikey',
    loadedBaseURL: '',
    slotsTouched: false,
    presetDraftByTarget: {},
    logOpen: false,
    logs: [],
    updateVersion: '',
    updateReady: false,
    restarting: false,
    inspectSeq: 0,
    booted: false,
    inventoryID: null,
    updateRequest: null,
    versionPatch: null,
    diagTesting: false,
    activeInstallBtn: '',
    auditRunning: false,
    auditRunID: '',
    auditDone: 0,
    auditDiagCtx: null,
    auditZoomMax: false,
    auditAppOrigSize: null,
    netCheck: null,
    netChecking: false,
    netCheckSeq: 0,
    lastNetCheckAt: 0,
    lastProxySig: '',
  };

  if (isNative) {
    $('btnMinimize').hidden = false;
    if ($('btnMaximize')) $('btnMaximize').hidden = false;
  }

  document.addEventListener('contextmenu', (e) => {
    if (!e.target.closest('input, textarea, [data-allow-copy]')) e.preventDefault();
  });

  $('dragRegion').addEventListener('mousedown', (e) => {
    if (!isNative || e.button !== 0 || e.target.closest('button, a, input')) return;
    e.preventDefault();
    postNative('drag');
  });

  $('btnMinimize').addEventListener('click', () => postNative('minimize'));
  $('btnClose').addEventListener('click', async () => {
    if (isNative) { postNative('close'); return; }
    try {
      const res = await apiPost('/api/shutdown', {});
      if (!res.ok || res.status === 409) {
        setStatus(res.error || t('status.busy'), 'warn', false);
        return;
      }
    } catch (e) {
      setStatus(t('status.reqFailed', { msg: e.message }), 'err', false);
      return;
    }
    exiting = true;
    window.close();
  });
  window.addEventListener('beforeunload', (e) => {
    if ((state.busy || localOp) && !exiting) {
      e.preventDefault();
      e.returnValue = '';
    }
  });
  window.__aoNotifyCloseBlocked = () => {
    setStatus(t('status.busy'), 'warn', false);
  };

  let keyFetchPending = false;
  const SAVED_KEY_MASK = '****************';
  const EYE_OPEN_SVG = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7-10-7-10-7Z"/><circle cx="12" cy="12" r="3"/></svg>';
  const EYE_OFF_SVG = '<svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M9.88 9.88a3 3 0 1 0 4.24 4.24"/><path d="M10.73 5.08A10.43 10.43 0 0 1 12 5c6.5 0 10 7 10 7a13.16 13.16 0 0 1-1.67 2.68"/><path d="M6.61 6.61A13.53 13.53 0 0 0 2 12s3.5 7 10 7a9.74 9.74 0 0 0 5.39-1.61"/><line x1="2" y1="2" x2="22" y2="22"/></svg>';
  const CHECK_ICO_SVG = '<svg width="12" height="12" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M3 8.5 6.5 12 13 4.5"/></svg>';
  const ZOOM_MAX_SVG = '<svg width="13" height="13" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M10 2h4v4M6 14H2v-4M14 2l-4.5 4.5M2 14l4.5-4.5"/></svg>';
  const ZOOM_RESTORE_SVG = '<svg width="13" height="13" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M14 6h-4V2M2 10h4v4M10 6l4-4M6 10l-4 4"/></svg>';
  const kindIconSVG = (kind, size = 14) => (kind === 'app'
    ? `<svg width="${size}" height="${size}" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.45" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="2" y="2.5" width="12" height="11" rx="2"/><path d="M2 6h12"/></svg>`
    : `<svg width="${size}" height="${size}" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.45" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="2" y="2.5" width="12" height="11" rx="2"/><path d="m5 7 2 1.75L5 10.5M8.5 10.5H11"/></svg>`);

  let saveFeedbackTimer = null;
  const clearSaveFeedback = (restoreLabel = true) => {
    if (saveFeedbackTimer) { clearTimeout(saveFeedbackTimer); saveFeedbackTimer = null; }
    if (!state.saveJustDone) return;
    state.saveJustDone = false;
    const btn = $('btnSaveCfg');
    if (btn) {
      btn.classList.remove('is-saved');
      if (restoreLabel) btn.textContent = t('cfg.saveBtn');
    }
  };
  const flashSaveFeedback = () => {
    clearSaveFeedback(false);
    const btn = $('btnSaveCfg');
    if (!btn) return;
    state.saveJustDone = true;
    btn.classList.add('is-saved');
    btn.innerHTML = CHECK_ICO_SVG;
    btn.appendChild(document.createTextNode(t('cfg.savedBtn')));
    saveFeedbackTimer = setTimeout(() => {
      saveFeedbackTimer = null;
      clearSaveFeedback(true);
      syncSaveBtnState();
    }, 1200);
  };

  const updateKeyVisUI = () => {
    const inp = $('inpAPIKey');
    const btn = $('btnToggleKeyVis');
    if (inp) inp.type = state.keyRevealed ? 'text' : 'password';
    if (btn) {
      const lbl = t(state.keyRevealed ? 'cfg.hideKey' : 'cfg.showKey');
      btn.innerHTML = state.keyRevealed ? EYE_OFF_SVG : EYE_OPEN_SVG;
      btn.title = lbl;
      btn.setAttribute('aria-label', lbl);
      btn.setAttribute('aria-pressed', state.keyRevealed ? 'true' : 'false');
      btn.disabled = state.busy || keyFetchPending;
    }
  };
  const resetKeyVisibility = (clearIfVault = true, restoreSavedMask = false) => {
    const inp = $('inpAPIKey');
    if (inp) {
      if (restoreSavedMask) {
        inp.value = SAVED_KEY_MASK;
        state.keyMaskedSaved = true;
      } else if (clearIfVault && (state.keyFromVault || state.keyMaskedSaved)) {
        inp.value = '';
        state.keyMaskedSaved = false;
      }
    } else {
      state.keyMaskedSaved = false;
    }
    state.keyRevealed = false;
    state.keyFromVault = false;
    updateKeyVisUI();
  };
  updateKeyVisUI();

  document.body.dataset.view = 'boot';
  const setView = (v) => {
    if (v !== 'main') clearSaveFeedback(true);
    if (v !== 'main' && (state.keyFromVault || state.keyRevealed)) {
      const tg = currentTargetObj();
      const hasKey = Boolean(tg?.key_configured) || Boolean(tg?.saved_profile?.has_key);
      if (state.keyFromVault) {
        resetKeyVisibility(true, hasKey && sameEffectiveBaseURL(state.loadedBaseURL, $('inpBaseURL').value, tg));
      } else {
        state.keyRevealed = false;
        updateKeyVisUI();
      }
    }
    state.view = v;
    document.body.dataset.view = v;
    $('mainView').hidden = v !== 'main';
    $('maintView').hidden = v !== 'maint';
    if (v !== 'maint') $('diagDetails').open = false;
    $('btnOpenSettings').classList.toggle('is-active', v === 'maint');
  };
  const GITHUB_REPO_URL = 'https://github.com/dingjiai/agent-onboard';
  $('btnOpenGitHub')?.addEventListener('click', () => {
    if (isNative) { postNative('open_github'); return; }
    window.open(GITHUB_REPO_URL, '_blank', 'noopener,noreferrer');
  });
  $('btnOpenSettings').addEventListener('click', () => {
    if (!state.booted) return;
    setView(state.view === 'maint' ? 'main' : 'maint');
  });
  $('btnBackMain').addEventListener('click', () => setView('main'));
  document.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape') return;
    if ($('diagDialog').open || $('auditDialog').open || $('compDetailDialog').open || $('uninstallDialog').open || $('uninstallConfirmDialog').open || $('envQueueDialog').open || $('advConfigDialog').open) return;
    if (state.logOpen) {
      e.preventDefault();
      setLogOpen(false);
      return;
    }
    if (state.view === 'maint' && !state.busy) {
      e.preventDefault();
      setView('main');
    }
  });

  const allTargets = () => state.summary?.targets || [];

  const targetGroups = () => {
    const groups = [];
    const byId = {};
    for (const tg of allTargets()) {
      const gid = tg.group_id || tg.target_id;
      if (!byId[gid]) {
        byId[gid] = { id: gid, name: tg.group_name || tg.display_name, targets: [] };
        groups.push(byId[gid]);
      }
      byId[gid].targets.push(tg);
    }
    for (const g of groups) {
      g.targets.sort((a, b) => (a.kind === 'app' ? 0 : 1) - (b.kind === 'app' ? 0 : 1));
    }
    return groups;
  };

  const currentTargetObj = () => {
    const groups = targetGroups();
    if (!groups.length) return null;
    const grp = groups.find((g) => g.id === state.activeGroup) || groups[0];
    const wanted = state.activeTargetByGroup[grp.id];
    return grp.targets.find((tg) => tg.target_id === wanted) || grp.targets[0];
  };

  const scopeOf = (tg) => tg?.auth_scope || tg?.target_id || '';
  const groupLabel = (tg) => tg?.group_name || tg?.display_name || tg?.target_id || '';
  const targetTabLabel = (tg) => (tg?.kind === 'app' ? t('env.targetApp') : t('env.targetCLI'));
  const updateAuthModeCopy = (tg = currentTargetObj()) => {
    const isAgy = (tg?.group_id || tg?.target_id) === 'antigravity';
    const lbl = $('authModeLabel');
    const optX = $('optAuthModeXAPIKey');
    const optB = $('optAuthModeBearer');
    if (lbl) lbl.textContent = t(isAgy ? 'cfg.authModeLabel.antigravity' : 'cfg.authModeLabel');
    if (optX) optX.textContent = t(isAgy ? 'cfg.authModeXAPIKey.antigravity' : 'cfg.authModeXAPIKey');
    if (optB) optB.textContent = t(isAgy ? 'cfg.authModeBearer.antigravity' : 'cfg.authModeBearer');
  };

  const updateLogToggleLabel = () => {
    const lbl = $('logToggleText') || $('btnToggleLog');
    lbl.textContent = state.logOpen ? t('log.hide') : t('log.show');
    $('btnToggleLog').classList.toggle('is-active', state.logOpen);
  };
  const setLogOpen = (open) => {
    state.logOpen = Boolean(open);
    const drawer = $('logDrawer');
    if (drawer) {
      drawer.classList.toggle('is-open', state.logOpen);
      drawer.inert = !state.logOpen;
      drawer.setAttribute('aria-hidden', state.logOpen ? 'false' : 'true');
    }
    updateLogToggleLabel();
    if (state.logOpen) $('logBox').scrollTop = $('logBox').scrollHeight;
  };

  let statusClearTimer = null;
  let statusKind = 'ok';
  const syncDrawerDot = () => {
    const dot = $('drawerDot');
    if (!dot) return;
    dot.hidden = !state.busy && !$('drawerText').textContent.trim();
  };
  const scheduleStatusFade = () => {
    if (statusClearTimer) { clearTimeout(statusClearTimer); statusClearTimer = null; }
    if (statusKind === 'ok' && !state.busy && !exiting) {
      statusClearTimer = setTimeout(() => {
        statusClearTimer = null;
        if (statusKind === 'ok' && !state.busy && !exiting) {
          $('drawerText').textContent = '';
          $('drawerText').title = '';
          syncDrawerDot();
        }
      }, 10000);
    }
  };
  const setStatus = (text, kind = 'ok', openLog = false) => {
    if (statusClearTimer) { clearTimeout(statusClearTimer); statusClearTimer = null; }
    statusKind = kind;
    const msg = text || (kind === 'ok' ? '' : t('status.ready'));
    $('drawerText').textContent = msg;
    $('drawerText').title = msg;
    const dot = $('drawerDot');
    dot.className = 'status-dot' + (kind === 'busy' ? ' busy' : kind === 'warn' ? ' warn' : kind === 'err' ? ' err' : '');
    syncDrawerDot();
    if (openLog) setLogOpen(true);
    else updateLogToggleLabel();
    if (kind === 'ok' && $('drawerText').textContent) scheduleStatusFade();
  };
  syncDrawerDot();

  const syncAsideCard = () => {
    const clearEl = $('asideAllClear');
    if (!clearEl) return;
    const hasContent = !$('regConflictBar')?.hidden || !$('opWarnBar')?.hidden || !$('wsBar')?.hidden;
    clearEl.hidden = hasContent;
  };
  const hideOpWarnings = () => {
    const bar = $('opWarnBar');
    if (bar) bar.hidden = true;
    const txt = $('opWarnText');
    if (txt) txt.textContent = '';
    syncAsideCard();
  };
  $('btnCloseOpWarn')?.addEventListener('click', hideOpWarnings);
  const applyActionSuccess = (okMsg, warnings) => {
    const list = Array.isArray(warnings)
      ? warnings.map((w) => String(w || '').trim()).filter(Boolean)
      : [];
    if (list.length === 0) {
      hideOpWarnings();
      setStatus(okMsg, 'ok', false);
      return;
    }
    const bar = $('opWarnBar');
    const txt = $('opWarnText');
    if (bar && txt) {
      txt.textContent = list.map((w) => `⚠ ${w}`).join('\n');
      bar.hidden = false;
    }
    syncAsideCard();
    for (const w of list) {
      if (!state.logs.slice(-8).some((l) => l.includes(w))) {
        appendLog(`[WARN] ${w}`);
      }
    }
    setStatus(`${okMsg} · ${list[0]}`, 'warn', false);
  };

  $('btnToggleLog').addEventListener('click', () => setLogOpen(!state.logOpen));
  $('btnCloseLog').addEventListener('click', () => setLogOpen(false));
  $('btnQuickUninstall')?.addEventListener('click', () => $('btnOpenUninstall')?.click());
  $('btnQuickUpdate')?.addEventListener('click', () => $('btnCheckUpdate')?.click());

  const setBtnLoading = (btn, label) => {
    if (!btn) return;
    btn.textContent = '';
    const sp = document.createElement('span');
    sp.className = 'ao-spinner sm';
    sp.setAttribute('aria-hidden', 'true');
    btn.append(sp, document.createTextNode(label));
  };

  const appendLog = (line) => {
    if (!line) return;
    state.logs.push(line);
    if (state.logs.length > 200) state.logs.shift();
    const box = $('logBox');
    box.textContent = state.logs.join('\n');
    if (state.logOpen) box.scrollTop = box.scrollHeight;
    if (state.diagTesting) {
      const dl = $('diagLiveLog');
      dl.textContent = dl.textContent ? `${dl.textContent}\n${line}` : line;
      dl.scrollTop = dl.scrollHeight;
    }
    if (state.activeInstallBtn) {
      const clean = String(line).replace(/^[•\s]+/, '').trim();
      if (clean) {
        $('drawerText').textContent = clean;
        syncDrawerDot();
        if ($('compDetailDialog').open) setCompDetailNotice(clean, 'info');
        if (state.activeInstallBtn === 'queue' && $('envQueueDialog').open) {
          const ql = $('envQueueLive');
          ql.textContent = clean;
          ql.className = 'uninstall-notice info';
          ql.hidden = false;
        }
      }
    }
  };

  let localOp = false;
  let exiting = false;
  const setBusy = (busy, label) => {
    const locked = busy || exiting;
    state.busy = locked;
    document.body.dataset.busy = locked ? 'true' : 'false';
    if (locked) clearSaveFeedback(true);
    document.querySelectorAll('.env-rows input[type="checkbox"], #advPresetsList input, #advPresetsList button').forEach((el) => { el.disabled = locked; });
    if (locked && typeof closePresetSelectMenu === 'function') closePresetSelectMenu();
    document.querySelectorAll('button').forEach((b) => {
      if (['btnMinimize', 'btnMaximize', 'btnClose', 'btnToggleLog', 'btnCloseLog', 'btnOpenSettings', 'btnOpenGitHub', 'btnNetStatus', 'btnBackMain', 'btnCloseDiag', 'btnCopyRegCmd', 'btnCloseOpWarn', 'btnAuditZoom', 'btnCloseAudit', 'btnAuditCancel'].includes(b.id)) return;
      b.disabled = locked;
    });
    ['inpBaseURL', 'inpAPIKey', 'inpModel', 'inpOpusModel', 'inpSonnetModel', 'inpHaikuModel', 'selAuthMode', 'chkDeviceAuth', 'selAuditModel', 'selAuditEffort', 'selCompHistoryVer'].forEach((id) => {
      const el = $(id);
      if (el) el.disabled = locked;
    });
    if (locked) {
      if (label) setStatus(label, exiting ? 'ok' : 'busy', false);
      else if (!exiting) setStatus(t('status.busy'), 'busy', false);
    } else {
      $('drawerDot').classList.remove('busy');
      if (statusKind === 'busy') setStatus('', 'ok', false);
      else if (statusKind === 'ok' && $('drawerText').textContent) scheduleStatusFade();
      syncDrawerDot();
      render();
    }
  };
  const runLocalOp = async (label, fn) => {
    localOp = true;
    setBusy(true, label);
    try {
      await fn();
    } finally {
      localOp = false;
      setBusy(false, '');
    }
  };
  const runComponentOp = async (label, fn) => {
    state.updateRequest?.abort();
    let refreshed = false;
    await runLocalOp(label, async () => {
      await fn();
      if (!exiting) refreshed = await refresh(true);
    });
    if (refreshed) void refreshUpdatesOnly();
  };
  const act = (label, fn, openLogOnErr = true) => runLocalOp(label, async () => {
    try {
      await fn();
    } catch (e) {
      setStatus(t('status.reqFailed', { msg: e.message }), 'err', openLogOnErr);
    }
  });

  const setSelfUpdate = (ver, ready) => {
    state.updateVersion = ver || '';
    state.updateReady = Boolean(ver && ready);
    const btn = $('btnRestartUpdate');
    btn.hidden = !ver;
    btn.classList.toggle('is-ready', state.updateReady);
    if (ver) btn.textContent = t(state.updateReady ? 'status.restartUpdateBtn' : 'status.downloadUpdateBtn', { ver });
  };

  const normalizeVer = (v) => String(v || '').trim().replace(/^[vV]+/, '');

  const makeCompChip = ({ name, version = '', showVersion = false, optional = false, installed, meetsMin = true, updateAvailable = false, title = '', onClick }) => {
    const chip = document.createElement('button');
    chip.type = 'button';
    chip.className = 'env-chip';
    const verClean = normalizeVer(version);
    const appendVer = () => {
      if (!showVersion || !installed || !verClean) return;
      const vSpan = document.createElement('span');
      vSpan.className = 'env-chip-ver';
      vSpan.textContent = `v${verClean}`;
      chip.appendChild(vSpan);
    };
    if (!installed && optional) {
      chip.classList.add('is-optional-missing');
      chip.textContent = `+ ${name}`;
    } else if (!installed || !meetsMin) {
      chip.classList.add('is-warn');
      const dot = document.createElement('span');
      dot.className = 'env-chip-dot';
      dot.setAttribute('aria-hidden', 'true');
      chip.append(dot, document.createTextNode(name));
      appendVer();
    } else if (updateAvailable) {
      chip.classList.add('is-update');
      const dot = document.createElement('span');
      dot.className = 'env-chip-dot';
      dot.setAttribute('aria-hidden', 'true');
      chip.append(dot, document.createTextNode(name));
      appendVer();
      const up = document.createElement('span');
      up.className = 'env-chip-up';
      up.setAttribute('aria-hidden', 'true');
      up.textContent = '↑';
      chip.appendChild(up);
    } else {
      chip.classList.add('is-ok');
      const dot = document.createElement('span');
      dot.className = 'env-chip-dot';
      dot.setAttribute('aria-hidden', 'true');
      chip.append(dot, document.createTextNode(name));
      appendVer();
    }
    chip.disabled = state.busy;
    const tipParts = [title || name];
    if (installed && verClean) tipParts.push(`v${verClean}`);
    chip.title = tipParts.join(' · ');
    chip.addEventListener('click', onClick);
    return chip;
  };

  const brandIconSVG = (gid) => {
    if (gid === 'codex') {
      return '<svg width="18" height="18" viewBox="0 0 24 24" aria-hidden="true"><defs><linearGradient id="ao-codex-grad" x1="12" y1="0" x2="12" y2="24" gradientUnits="userSpaceOnUse"><stop stop-color="#B1A7FF"/><stop offset=".5" stop-color="#7A9DFF"/><stop offset="1" stop-color="#3941FF"/></linearGradient></defs><path fill="url(#ao-codex-grad)" fill-rule="evenodd" clip-rule="evenodd" d="M8.086.457a6.105 6.105 0 013.046-.415c1.333.153 2.521.72 3.564 1.7a.117.117 0 00.107.029c1.408-.346 2.762-.224 4.061.366l.063.03.154.076c1.357.703 2.33 1.77 2.918 3.198.278.679.418 1.388.421 2.126a5.655 5.655 0 01-.18 1.631.167.167 0 00.04.155 5.982 5.982 0 011.578 2.891c.385 1.901-.01 3.615-1.183 5.14l-.182.22a6.063 6.063 0 01-2.934 1.851.162.162 0 00-.108.102c-.255.736-.511 1.364-.987 1.992-1.199 1.582-2.962 2.462-4.948 2.451-1.583-.008-2.986-.587-4.21-1.736a.145.145 0 00-.14-.032c-.518.167-1.04.191-1.604.185a5.924 5.924 0 01-2.595-.622 6.058 6.058 0 01-2.146-1.781c-.203-.269-.404-.522-.551-.821a7.74 7.74 0 01-.495-1.283 6.11 6.11 0 01-.017-3.064.166.166 0 00.008-.074.115.115 0 00-.037-.064 5.958 5.958 0 01-1.38-2.202 5.196 5.196 0 01-.333-1.589 6.915 6.915 0 01.188-2.132c.45-1.484 1.309-2.648 2.577-3.493.282-.188.55-.334.802-.438.286-.12.573-.22.861-.304a.129.129 0 00.087-.087A6.016 6.016 0 015.635 2.31C6.315 1.464 7.132.846 8.086.457zm-.804 7.85a.848.848 0 00-1.473.842l1.694 2.965-1.688 2.848a.849.849 0 001.46.864l1.94-3.272a.849.849 0 00.007-.854l-1.94-3.393zm5.446 6.24a.849.849 0 000 1.695h4.848a.849.849 0 000-1.696h-4.848z"/></svg>';
    }
    if (gid === 'claude') {
      return '<svg width="18" height="18" viewBox="0 0 24 24" fill="#D97757" aria-hidden="true"><path d="m4.7144 15.9555 4.7174-2.6471.079-.2307-.079-.1275h-.2307l-.7893-.0486-2.6956-.0729-2.3375-.0971-2.2646-.1214-.5707-.1215-.5343-.7042.0546-.3522.4797-.3218.686.0608 1.5179.1032 2.2767.1578 1.6514.0972 2.4468.255h.3886l.0546-.1579-.1336-.0971-.1032-.0972L6.973 9.8356l-2.55-1.6879-1.3356-.9714-.7225-.4918-.3643-.4614-.1578-1.0078.6557-.7225.8803.0607.2246.0607.8925.686 1.9064 1.4754 2.4893 1.8336.3643.3035.1457-.1032.0182-.0728-.164-.2733-1.3539-2.4467-1.445-2.4893-.6435-1.032-.17-.6194c-.0607-.255-.1032-.4674-.1032-.7285L6.287.1335 6.6997 0l.9957.1336.419.3642.6192 1.4147 1.0018 2.2282 1.5543 3.0296.4553.8985.2429.8318.091.255h.1579v-.1457l.1275-1.706.2368-2.0947.2307-2.6957.0789-.7589.3764-.9107.7468-.4918.5828.2793.4797.686-.0668.4433-.2853 1.8517-.5586 2.9021-.3643 1.9429h.2125l.2429-.2429.9835-1.3053 1.6514-2.0643.7286-.8196.85-.9046.5464-.4311h1.0321l.759 1.1293-.34 1.1657-1.0625 1.3478-.8804 1.1414-1.2628 1.7-.7893 1.36.0729.1093.1882-.0183 2.8535-.607 1.5421-.2794 1.8396-.3157.8318.3886.091.3946-.3278.8075-1.967.4857-2.3072.4614-3.4364.8136-.0425.0304.0486.0607 1.5482.1457.6618.0364h1.621l3.0175.2247.7892.522.4736.6376-.079.4857-1.2142.6193-1.6393-.3886-3.825-.9107-1.3113-.3279h-.1822v.1093l1.0929 1.0686 2.0035 1.8092 2.5075 2.3314.1275.5768-.3218.4554-.34-.0486-2.2039-1.6575-.85-.7468-1.9246-1.621h-.1275v.17l.4432.6496 2.3436 3.5214.1214 1.0807-.17.3521-.6071.2125-.6679-.1214-1.3721-1.9246L14.38 17.959l-1.1414-1.9428-.1397.079-.674 7.2552-.3156.3703-.7286.2793-.6071-.4614-.3218-.7468.3218-1.4753.3886-1.9246.3157-1.53.2853-1.9004.17-.6314-.0121-.0425-.1397.0182-1.4328 1.9672-2.1796 2.9446-1.7243 1.8456-.4128.164-.7164-.3704.0667-.6618.4008-.5889 2.386-3.0357 1.4389-1.882.929-1.0868-.0062-.1579h-.0546l-6.3385 4.1164-1.1293.1457-.4857-.4554.0608-.7467.2307-.2429 1.9064-1.3114Z"/></svg>';
    }
    if (gid === 'antigravity') {
      return '<svg width="18" height="18" viewBox="0 0 24 24" aria-hidden="true"><defs><clipPath id="ao-agy-clip"><path d="M19.94 20.59c1.09.82 2.73.27 1.23-1.23C16.67 15 17.62 3 12.03 3S7.39 15 2.89 19.36c-1.64 1.64.14 2.05 1.23 1.23c4.23-2.86 3.95-7.91 7.91-7.91s3.68 5.05 7.91 7.91z"/></clipPath><radialGradient id="ao-agy-g" cx="5" cy="18" r="11" gradientUnits="userSpaceOnUse"><stop offset="0" stop-color="#00B95C"/><stop offset=".65" stop-color="#00B95C" stop-opacity=".75"/><stop offset="1" stop-color="#00B95C" stop-opacity="0"/></radialGradient><radialGradient id="ao-agy-y" cx="10.5" cy="13" r="8.5" gradientUnits="userSpaceOnUse"><stop offset="0" stop-color="#FFE432"/><stop offset=".6" stop-color="#FFE432" stop-opacity=".75"/><stop offset="1" stop-color="#FFE432" stop-opacity="0"/></radialGradient><radialGradient id="ao-agy-r" cx="17.5" cy="16.5" r="9.5" gradientUnits="userSpaceOnUse"><stop offset="0" stop-color="#FC413D"/><stop offset=".6" stop-color="#FC413D" stop-opacity=".75"/><stop offset="1" stop-color="#FC413D" stop-opacity="0"/></radialGradient></defs><g clip-path="url(#ao-agy-clip)"><rect width="24" height="24" fill="#3186FF"/><rect width="24" height="24" fill="url(#ao-agy-g)"/><rect width="24" height="24" fill="url(#ao-agy-y)"/><rect width="24" height="24" fill="url(#ao-agy-r)"/></g></svg>';
    }
    return '<svg width="18" height="18" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.8" aria-hidden="true"><circle cx="12" cy="12" r="7"/></svg>';
  };

  const renderTargetTabs = (groups, grp, tg) => {
    const tabList = $('groupTabs');
    tabList.innerHTML = '';
    for (const g of groups) {
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'agent-tab';
      btn.setAttribute('role', 'tab');
      btn.setAttribute('aria-selected', g.id === grp.id ? 'true' : 'false');
      btn.title = g.name;
      btn.setAttribute('aria-label', g.name);
      const ico = document.createElement('span');
      ico.className = 'tab-icon';
      ico.innerHTML = brandIconSVG(g.id);
      const lbl = document.createElement('span');
      lbl.className = 'tab-label';
      lbl.textContent = g.name;
      btn.append(ico, lbl);
      btn.disabled = state.busy;
      btn.addEventListener('click', () => {
        if (state.busy || state.activeGroup === g.id) return;
        clearSaveFeedback(true);
        const prevScope = scopeOf(currentTargetObj());
        state.activeGroup = g.id;
        if (scopeOf(currentTargetObj()) !== prevScope) {
          state.dirty = false;
          state.slotsTouched = false;
          resetKeyVisibility(true);
        }
        render();
      });
      tabList.appendChild(btn);
    }

    const targetRow = $('targetRow');
    const kindTag = $('targetKindTag');
    targetRow.innerHTML = '';
    const isSingleTarget = grp.targets.length <= 1;
    targetRow.hidden = grp.targets.length === 0;
    targetRow.classList.toggle('is-single', isSingleTarget);
    if (kindTag) {
      kindTag.textContent = '';
      kindTag.hidden = true;
    }
    for (const item of grp.targets) {
      const b = document.createElement('button');
      b.type = 'button';
      const isActive = item.target_id === tg.target_id;
      b.className = 'target-mode-btn' + (isActive ? ' is-active' : '');
      b.setAttribute('role', 'tab');
      b.setAttribute('aria-selected', isActive ? 'true' : 'false');
      b.innerHTML = kindIconSVG(item.kind, 14);
      b.appendChild(document.createTextNode(targetTabLabel(item)));
      if (item.kind === 'app') {
        const rec = document.createElement('span');
        rec.className = 'target-rec-tag';
        rec.textContent = t('env.targetRec');
        b.appendChild(rec);
      }
      b.disabled = state.busy;
      b.addEventListener('click', () => {
        if (state.busy || tg.target_id === item.target_id) return;
        clearSaveFeedback(true);
        const prevScope = scopeOf(tg);
        state.activeTargetByGroup[grp.id] = item.target_id;
        if (scopeOf(item) !== prevScope) {
          state.dirty = false;
          state.slotsTouched = false;
          resetKeyVisibility(true);
        }
        render();
      });
      targetRow.appendChild(b);
    }

    const regConflicts = tg.registry_conflicts || [];
    const regBar = $('regConflictBar');
    if (regConflicts.length > 0) {
      $('regConflictText').textContent = t('reg.banner', { vars: regConflicts.map((c) => `${c.scope}\\${c.name}`).join(', ') });
      regBar.hidden = false;
    } else {
      regBar.hidden = true;
    }
    syncAsideCard();
  };

  const uncheckedEnv = new Set();
  const envItems = (tg) => {
    const entries = [...(tg.required_deps || []), { id: tg.target_id }];
    return entries.map(({ id, meets_min }) => {
      const comp = state.summary.components[id];
      const key = `${tg.target_id}:${id}`;
      const manual = comp.installed && !comp.managed && comp.driver !== 'msstore';
      const eligible = !comp.installed || (comp.update_available && !comp.update_failed && !manual);
      return { id, key, name: comp.name, isUpdate: comp.installed, belowMin: meets_min === false, eligible, selected: eligible && !uncheckedEnv.has(key) };
    });
  };

  const renderEnvAction = (items) => {
    const btn = $('btnEnvAction');
    const installing = items.some((item) => item.selected && !item.isUpdate);
    const updating = items.some((item) => item.selected && item.isUpdate);
    btn.className = 'btn env-action-btn';
    delete btn.dataset.variant;
    btn.disabled = state.busy || (!installing && !updating);
    if (installing) {
      const fresh = items.every((item) => !item.isUpdate);
      btn.textContent = t(updating ? 'env.installAndUpdate' : fresh ? 'env.oneClickInstall' : 'env.completeInstall');
    } else if (updating) {
      btn.textContent = t('env.oneClickUpdate');
      btn.dataset.variant = 'outline';
      btn.classList.add(items.some((item) => item.selected && item.belowMin) ? 'btn-warn-accent' : 'btn-update-accent');
    } else {
      btn.className = 'env-action-btn is-ready';
      const components = items.map((item) => state.summary.components[item.id]);
      if (items.some((item) => item.eligible)) btn.textContent = t('env.noneSelected');
      else if (components.some((comp) => comp.update_failed)) btn.textContent = t('comp.checkFailed');
      else if (components.some((comp) => comp.update_available)) btn.textContent = t('comp.manualUpdate');
      else if (items.some((item) => item.belowMin)) btn.textContent = t('comp.statusBelowMin');
      else if (components.every((comp) => comp.confirmed_latest)) btn.textContent = t('env.upToDate');
      else btn.textContent = t(state.updateRequest ? 'comp.checkingLatest' : 'env.installedBtn');
    }
  };

  const renderEnvCard = (tg) => {
    const items = envItems(tg);
    const addChoice = (container, id) => {
      const item = items.find((entry) => entry.id === id);
      if (!item.eligible) return;
      const box = document.createElement('input');
      box.type = 'checkbox';
      box.className = 'input';
      box.checked = item.selected;
      box.disabled = state.busy;
      box.setAttribute('aria-label', t(item.isUpdate ? 'env.selectUpdate' : 'env.selectInstall', { name: item.name }));
      box.addEventListener('change', () => {
        if (box.checked) uncheckedEnv.delete(item.key);
        else uncheckedEnv.add(item.key);
        renderEnvAction(envItems(tg));
      });
      container.appendChild(box);
    };
    const appendEnvItem = (container, id, chipOpts) => {
      const wrap = document.createElement('span');
      wrap.className = 'env-item';
      if (id) addChoice(wrap, id);
      wrap.appendChild(makeCompChip(chipOpts));
      container.appendChild(wrap);
    };
    const cliBox = $('clientBadges');
    cliBox.innerHTML = '';
    appendEnvItem(cliBox, tg.target_id, {
      name: tg.display_name,
      version: tg.version || '',
      showVersion: true,
      installed: Boolean(tg.installed),
      meetsMin: true,
      updateAvailable: Boolean(tg.update_available),
      title: tg.short_desc || tg.display_name,
      onClick: () => openCompDetailDialog('main', tg.target_id),
    });

    const reqBox = $('reqDepBadges');
    reqBox.innerHTML = '';
    const reqDeps = tg.required_deps || [];
    if (!reqDeps.length) {
      const none = document.createElement('span');
      none.className = 'env-no-deps';
      none.textContent = t('env.noDeps');
      reqBox.appendChild(none);
    } else {
      for (const d of reqDeps) {
        appendEnvItem(reqBox, d.id, {
          name: d.name,
          version: d.version || '',
          showVersion: true,
          installed: Boolean(d.installed),
          meetsMin: Boolean(d.meets_min),
          updateAvailable: Boolean(d.update_available),
          title: d.min_version ? `${d.name} (${t('env.minVerReq', { ver: d.min_version })})` : d.name,
          onClick: () => openCompDetailDialog('required', d.id),
        });
      }
    }

    const recDeps = tg.recommended_deps || [];
    const recRow = $('recDepRow');
    const recBox = $('recDepBadges');
    recBox.innerHTML = '';
    if (recDeps.length > 0) {
      recRow.hidden = false;
      for (const d of recDeps) {
        appendEnvItem(recBox, '', {
          name: d.name,
          version: d.version || '',
          showVersion: false,
          optional: true,
          installed: Boolean(d.installed),
          meetsMin: true,
          updateAvailable: Boolean(d.update_available),
          title: d.reason || d.name,
          onClick: () => openCompDetailDialog('recommended', d.id),
        });
      }
    } else {
      recRow.hidden = true;
    }

    renderEnvAction(items);
  };

  const renderAuthCard = (tg, scope) => {
    const credState = tg.credential_state || ((tg.configured && tg.key_configured) ? 'api_key' : 'unconfigured');
    const savedProf = tg.saved_profile || null;
    const hasVaultKey = Boolean(savedProf && savedProf.has_key);
    const hasAPIKey = Boolean(tg.key_configured) || hasVaultKey;
    const hasOAuth = Boolean(tg.oauth_configured);

    const setTabIndicator = (dotEl, tagEl, tabBtn, isActiveCred, isConflict, isStandby, conflictTitle = '') => {
      dotEl.className = 'auth-dot ' + (isActiveCred ? 'is-active-cred' : isConflict ? 'is-conflict' : isStandby ? 'is-standby' : 'is-empty');
      if (isActiveCred) {
        tagEl.textContent = t('auth.badgeActive');
        tagEl.className = 'auth-tag is-ok';
        tagEl.hidden = false;
        tabBtn.title = '';
      } else if (isConflict) {
        tagEl.textContent = t('auth.badgeConflict');
        tagEl.className = 'auth-tag is-conflict';
        tagEl.hidden = false;
        tabBtn.title = conflictTitle;
      } else {
        tagEl.hidden = true;
        tagEl.textContent = '';
        tabBtn.title = '';
      }
    };
    const oauthTabBtn = $('authModeSeg').querySelector('[data-auth-tab="oauth"]');
    const apiKeyTabBtn = $('authModeSeg').querySelector('[data-auth-tab="apikey"]');
    setTabIndicator($('dotOAuth'), $('tagOAuth'), oauthTabBtn, credState === 'official_oauth', credState === 'conflict', hasOAuth, tg.conflict_reason || '');
    setTabIndicator($('dotAPIKey'), $('tagAPIKey'), apiKeyTabBtn, credState === 'api_key', credState === 'conflict', hasAPIKey, tg.conflict_reason || '');

    const prevCredState = state.prevCredStateByScope[scope];
    if (!state.authTabByScope[scope]) {
      if (credState === 'official_oauth' || credState === 'conflict') {
        state.authTabByScope[scope] = 'oauth';
      } else if (credState === 'api_key' || hasAPIKey) {
        state.authTabByScope[scope] = 'apikey';
      }
    } else if (!state.dirty && prevCredState && prevCredState !== credState) {
      if (credState === 'official_oauth') state.authTabByScope[scope] = 'oauth';
      else if (credState === 'api_key') state.authTabByScope[scope] = 'apikey';
      else if (credState === 'unconfigured' && !hasOAuth && !hasAPIKey) delete state.authTabByScope[scope];
    }
    state.prevCredStateByScope[scope] = credState;
    const authTab = state.authTabByScope[scope] || '';
    $('authModeSeg').querySelectorAll('[data-auth-tab]').forEach((b) => {
      b.classList.toggle('is-active', authTab !== '' && b.dataset.authTab === authTab);
      b.disabled = state.busy;
    });
    const choosePane = $('authChoosePane');
    if (choosePane) {
      choosePane.hidden = authTab !== '';
      choosePane.querySelectorAll('[data-auth-choose]').forEach((b) => {
        b.disabled = state.busy;
      });
    }
    $('authOAuthPane').hidden = authTab !== 'oauth';
    $('authAPIKeyPane').hidden = authTab !== 'apikey';

    const gid = tg.group_id || tg.target_id;
    const supportsAuthMode = Boolean(tg.supports_auth_mode);
    $('oauthDesc').textContent = tOrEmpty('auth.oauthDesc.' + gid);

    $('oauthActiveNote').hidden = credState !== 'official_oauth';
    const conflictNoteEl = $('oauthConflictNote');
    if (credState === 'conflict' && tg.conflict_reason) {
      conflictNoteEl.textContent = tg.conflict_reason;
      conflictNoteEl.hidden = false;
    } else {
      conflictNoteEl.hidden = true;
    }
    $('deviceAuthWrap').hidden = !tg.supports_dev_auth;

    const loginBtn = $('btnOfficialLogin');
    const canLogin = Boolean(tg.installed);
    if (hasOAuth) {
      loginBtn.dataset.variant = 'outline';
      loginBtn.textContent = t('auth.reloginBtn');
    } else {
      delete loginBtn.dataset.variant;
      loginBtn.textContent = t('auth.loginBtn');
    }
    loginBtn.disabled = state.busy || !canLogin;
    loginBtn.title = canLogin ? '' : t('cfg.installFirst', { name: tg.display_name });

    const useOAuthBtn = $('btnUseOAuth');
    if (useOAuthBtn) {
      useOAuthBtn.hidden = !(hasOAuth && credState !== 'official_oauth');
      useOAuthBtn.disabled = state.busy;
    }

    if (!state.saveJustDone) {
      $('btnSaveCfg').textContent = t('cfg.saveBtn');
      $('btnSaveCfg').classList.remove('is-saved');
    }

    const supportsModelSlots = gid === 'claude';
    $('authModeWrap').hidden = !supportsAuthMode;
    updateAuthModeCopy(tg);
    $('claudeSlotsDetails').hidden = !supportsModelSlots;
    if (!state.dirty) {
      const cfgSrc = tg.key_configured ? tg : (savedProf || {});
      const nextBaseURL = cfgSrc.base_url || '';
      const keepVaultReveal = state.keyRevealed && state.keyFromVault && hasAPIKey && sameEffectiveBaseURL(state.loadedBaseURL, nextBaseURL, tg);
      $('inpBaseURL').value = nextBaseURL;
      state.loadedBaseURL = nextBaseURL;
      state.slotsTouched = false;
      if (!keepVaultReveal) {
        resetKeyVisibility(true, hasAPIKey);
      }
      $('inpModel').value = cfgSrc.model || '';
      $('inpOpusModel').value = supportsModelSlots ? (cfgSrc.opus_model || '') : '';
      $('inpSonnetModel').value = supportsModelSlots ? (cfgSrc.sonnet_model || '') : '';
      $('inpHaikuModel').value = supportsModelSlots ? (cfgSrc.haiku_model || '') : '';
      if (supportsAuthMode) {
        const mode = cfgSrc.auth_mode || defaultAuthMode(tg, nextBaseURL);
        $('selAuthMode').value = mode === 'bearer' ? 'bearer' : 'x_api_key';
      }
    }
    updateKeyVisUI();
    updateAdvButton(tg);
    $('inpAPIKey').placeholder = '';
    $('inpBaseURL').placeholder = tg.default_base_url || '';
    $('inpModel').placeholder = '';
    updateLaunchButton(tg);
  };

  const renderMaintView = (s) => {
    const wsDirEl = $('maintWorkspaceDir');
    const resetWsBtn = $('btnResetWorkspace');
    if (wsDirEl && resetWsBtn) {
      const wsDir = s.workspace_dir || '';
      wsDirEl.textContent = wsDir;
      wsDirEl.title = wsDir;
      const isCustomWs = Boolean(s.custom_workspace);
      resetWsBtn.disabled = state.busy || !isCustomWs;
      resetWsBtn.title = isCustomWs ? t('maint.wsResetTitle') : t('maint.wsAlreadyDefault');
    }
  };

  let diagnosticsRequest;
  $('diagDetails').addEventListener('toggle', async () => {
    diagnosticsRequest?.abort();
    const title = $('diagDetailsSummary');
    const diagList = $('diagList');
    diagList.replaceChildren();
    if (!$('diagDetails').open) {
      title.textContent = t('maint.diagSummaryDefault');
      return;
    }
    title.textContent = t('maint.diagLoading');
    diagnosticsRequest = new AbortController();
    const { signal } = diagnosticsRequest;
    let data;
    try {
      data = await apiGet('/api/inspect?diagnostics=1', signal);
    } catch (_) {
      if (!signal.aborted) title.textContent = t('maint.diagFailed');
      return;
    }
    if (signal.aborted) return;
    const adv = data.summary?.advanced_items;
    if (!data.ok || !Array.isArray(adv) || !adv.length) {
      title.textContent = t('maint.diagFailed');
      return;
    }
    const warns = data.summary.advanced_warn_count || 0;
    const fails = data.summary.advanced_fail_count || 0;
    title.textContent = fails > 0 || warns > 0
      ? t('maint.diagSummaryIssues', { fails, warns, total: adv.length })
      : t('maint.diagSummaryOk', { total: adv.length });
    for (const item of adv) {
      const row = document.createElement('div');
      row.className = 'row-between muted-xs';
      const left = document.createElement('span');
      left.textContent = item.name || item.Name || '';
      const right = document.createElement('span');
      right.className = 'diag-val';
      right.textContent = item.detail || item.Detail || '';
      row.append(left, right);
      diagList.appendChild(row);
    }
  });

  const render = () => {
    const s = state.summary;
    if (!s) return;
    $('verBadge').textContent = s.version || 'dev';

    const groups = targetGroups();
    if (!groups.length) return;
    if (!state.activeGroup || !groups.some((g) => g.id === state.activeGroup)) {
      state.activeGroup = groups[0].id;
    }
    const grp = groups.find((g) => g.id === state.activeGroup) || groups[0];
    const tg = currentTargetObj();
    if (!tg) return;
    state.activeTargetByGroup[grp.id] = tg.target_id;
    const scope = scopeOf(tg);

    renderTargetTabs(groups, grp, tg);
    renderEnvCard(tg);
    renderAuthCard(tg, scope);
    renderMaintView(s);

    if ($('compDetailDialog').open) renderCompDetailDialog();
    renderUninstallDialog();
    renderNetStatus();
  };

  const NET_SCOPE_ROWS = [
    { scope: 'codex', label: 'OpenAI (Codex)' },
    { scope: 'claude-cli', label: 'Anthropic (Claude)' },
    { scope: 'antigravity-cli', label: 'Google (Antigravity)' },
  ];

  const extractProxySig = (data) => data.proxy_signature || '';

  const formatNetScopeText = (sc) => {
    if (!sc) return t('net.checking');
    if (sc.status === 'ok') {
      const parts = [t('net.ok')];
      if (sc.exit_loc) parts.push(sc.exit_loc);
      if (sc.latency_ms > 0) parts.push(`${sc.latency_ms}ms`);
      return parts.join(' · ');
    }
    if (sc.geo_blocked || sc.error_category === 'geo_blocked') {
      return sc.exit_loc ? t('net.geoBlocked', { loc: sc.exit_loc }) : t('net.geoBlockedUnknown');
    }
    if (sc.error_category === 'hijacked' || sc.error_category === 'http_error') {
      return t('net.abnormal');
    }
    if (sc.error_category === 'proxy_auth') {
      return t('net.proxyAuth');
    }
    if (sc.error_category === 'blocked') {
      return t('net.blocked403');
    }
    return t('net.unreachable');
  };

  const renderNetStatus = () => {
    const dot = $('netStatusDot');
    const tip = $('netStatusTip');
    if (!dot || !tip) return;
    const curScope = scopeOf(currentTargetObj());
    const nc = state.netCheck;
    const curEntry = nc?.scopes?.[curScope];

    if (state.netChecking || !curEntry) {
      dot.className = 'status-dot is-checking';
    } else if (curEntry.status === 'ok') {
      dot.className = 'status-dot';
    } else if (curEntry.status === 'warn') {
      dot.className = 'status-dot warn';
    } else {
      dot.className = 'status-dot err';
    }

    tip.textContent = '';
    const proxyLine = document.createElement('div');
    proxyLine.className = 'net-tip-proxy';
    proxyLine.textContent = nc?.proxy?.label || t('net.proxyUnknown');
    tip.appendChild(proxyLine);

    const rowsWrap = document.createElement('div');
    rowsWrap.className = 'net-tip-rows';
    for (const item of NET_SCOPE_ROWS) {
      const sc = nc?.scopes?.[item.scope];
      const row = document.createElement('div');
      row.className = 'net-tip-row' + (item.scope === curScope ? ' is-current' : '');

      const nameWrap = document.createElement('span');
      nameWrap.className = 'net-tip-name';
      const rDot = document.createElement('span');
      if (state.netChecking && !sc) {
        rDot.className = 'status-dot is-checking';
      } else if (!sc) {
        rDot.className = 'status-dot is-checking';
      } else if (sc.status === 'ok') {
        rDot.className = 'status-dot';
      } else if (sc.status === 'warn') {
        rDot.className = 'status-dot warn';
      } else {
        rDot.className = 'status-dot err';
      }
      rDot.setAttribute('aria-hidden', 'true');
      nameWrap.append(rDot, document.createTextNode(item.label));

      const val = document.createElement('span');
      const stCls = sc && (sc.status === 'ok' || sc.status === 'warn' || sc.status === 'err') ? ` ${sc.status}` : '';
      val.className = 'net-tip-val' + stCls;
      val.textContent = formatNetScopeText(sc);

      row.append(nameWrap, val);
      rowsWrap.appendChild(row);
    }
    tip.appendChild(rowsWrap);

    const foot = document.createElement('div');
    foot.className = 'net-tip-foot';
    foot.textContent = state.netChecking ? t('net.tipChecking') : t('net.tipClickRecheck');
    tip.appendChild(foot);
  };

  const refreshNetCheck = async (force = false) => {
    if (exiting) return;
    if (!force && state.netChecking) return;
    const seq = ++state.netCheckSeq;
    state.netChecking = true;
    renderNetStatus();
    try {
      const data = await apiGet('/api/netcheck');
      if (seq !== state.netCheckSeq || exiting) return;
      if (data.ok && data.netcheck) {
        state.netCheck = data.netcheck;
        state.lastNetCheckAt = Date.now();
      }
    } catch (_) {
    } finally {
      if (seq === state.netCheckSeq) {
        state.netChecking = false;
        renderNetStatus();
      }
    }
  };

  $('btnNetStatus')?.addEventListener('click', () => {
    if (!exiting) void refreshNetCheck(true);
  });

  const copyText = async (text) => {
    try {
      if (navigator.clipboard && navigator.clipboard.writeText) {
        await navigator.clipboard.writeText(text);
        return true;
      }
    } catch (_) {}
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.style.position = 'fixed';
    ta.style.opacity = '0';
    document.body.appendChild(ta);
    ta.select();
    let ok = false;
    try { ok = document.execCommand('copy'); } catch (_) {}
    ta.remove();
    return ok;
  };

  $('btnCopyRegCmd').addEventListener('click', async () => {
    const tg = currentTargetObj();
    const list = tg?.registry_conflicts || [];
    if (!list.length) return;
    const cmd = list.map((c) => c.delete_cmd).join('\n');
    await copyText(cmd);
    setStatus(t('reg.copied'), 'ok', false);
  });

  const hideSavedKeyForTabSwitch = (tg) => {
    const hasKey = Boolean(tg?.key_configured) || Boolean(tg?.saved_profile?.has_key);
    const restoreMask = (state.keyFromVault || state.keyMaskedSaved) && hasKey && sameEffectiveBaseURL(state.loadedBaseURL, $('inpBaseURL').value, tg);
    resetKeyVisibility(true, restoreMask);
  };
  $('authModeSeg').addEventListener('click', (e) => {
    const btn = e.target.closest('[data-auth-tab]');
    const tg = currentTargetObj();
    if (!btn || !tg || state.busy) return;
    clearSaveFeedback(true);
    if (btn.dataset.authTab !== 'apikey') hideSavedKeyForTabSwitch(tg);
    state.authTabByScope[scopeOf(tg)] = btn.dataset.authTab;
    render();
  });
  $('authChoosePane')?.addEventListener('click', (e) => {
    const btn = e.target.closest('[data-auth-choose]');
    const tg = currentTargetObj();
    if (!btn || !tg || state.busy) return;
    if (btn.dataset.authChoose !== 'apikey') hideSavedKeyForTabSwitch(tg);
    state.authTabByScope[scopeOf(tg)] = btn.dataset.authChoose;
    render();
  });

  const runOfficialLoginAction = async (relogin) => {
    const tg = currentTargetObj();
    if (!tg || state.busy) return;
    const deviceAuth = Boolean(tg.supports_dev_auth) && $('chkDeviceAuth').checked;
    await act(t('auth.launching', { name: tg.display_name }), async () => {
      const res = await apiPost('/api/login', { target_id: tg.target_id, device_auth: deviceAuth, relogin: Boolean(relogin) });
      if (res.ok) {
        state.dirty = false;
        resetKeyVisibility(true);
        await refresh(false);
        const r = res.result || {};
        applyActionSuccess(
          r.launched_desktop_app ? t('auth.launchedDesktop') : t('auth.launchedWindow', { name: tg.display_name }),
          r.warnings,
        );
      } else {
        setStatus(res.title || res.error || t('auth.loginFailed'), 'err', true);
      }
      void refreshNetCheck(true);
    });
  };
  const activateAuthMode = async (mode) => {
    const tg = currentTargetObj();
    if (!tg || state.busy) return;
    await act(t('auth.switching', { name: tg.display_name }), async () => {
      const res = await apiPost('/api/auth/activate', { target_id: tg.target_id, mode });
      if (res.ok) {
        state.dirty = false;
        resetKeyVisibility(true);
        await refresh(false);
        applyActionSuccess(
          t(mode === 'oauth' ? 'auth.switchedOAuth' : 'auth.switchedAPIKey', { name: tg.display_name }),
          res.result?.warnings,
        );
      } else {
        setStatus(res.title || res.error || t('status.reqFailed', { msg: '' }), 'err', true);
      }
    });
  };
  const updateLaunchButton = (tg = currentTargetObj()) => {
    const launchBtn = $('btnLaunchClient');
    const wsBar = $('wsBar');
    const wsDirText = $('wsDirText');
    const pickBtn = $('btnPickWorkspace');
    if (!launchBtn) return;
    if (!tg) {
      launchBtn.disabled = true;
      launchBtn.textContent = t('cfg.launchDefault');
      launchBtn.title = '';
      if (wsBar) wsBar.hidden = true;
      syncAsideCard();
      return;
    }
    const isCLI = tg.kind === 'cli';
    const wsDir = state.summary?.workspace_dir || '';
    const text = t('cfg.openPrefix', { name: tg.display_name });
    launchBtn.innerHTML = kindIconSVG(tg.kind, 18);
    const lblSpan = document.createElement('span');
    lblSpan.className = 'launch-btn-text';
    lblSpan.textContent = text;
    launchBtn.appendChild(lblSpan);
    const canOpen = Boolean(tg.can_launch);
    launchBtn.disabled = state.busy || !canOpen;
    launchBtn.title = canOpen
      ? (isCLI && wsDir ? `${text}\n${wsDir}` : text)
      : t('cfg.installFirst', { name: tg.display_name });

    if (wsBar) {
      if (isCLI && wsDir) {
        wsDirText.textContent = wsDir;
        wsDirText.title = wsDir;
        wsBar.hidden = false;
      } else {
        wsBar.hidden = true;
      }
    }
    if (pickBtn) {
      pickBtn.disabled = state.busy;
      pickBtn.title = wsDir ? t('ws.pickTitleWithDir', { dir: wsDir }) : t('ws.pickTitle');
    }
    syncAsideCard();
  };

  const getTargetPresets = (tg = currentTargetObj()) => (Array.isArray(tg?.presets) ? tg.presets : []);

  const readEffectivePresets = (tg = currentTargetObj()) => {
    const tid = tg?.target_id || '';
    const items = getTargetPresets(tg);
    const draft = state.presetDraftByTarget[tid];
    const toggles = {};
    const values = {};
    for (const it of items) {
      const ctrl = it.control || 'switch';
      if (ctrl === 'select' || ctrl === 'text') {
        const val = draft?.values && Object.prototype.hasOwnProperty.call(draft.values, it.key)
          ? String(draft.values[it.key] ?? '')
          : String(it.value ?? '');
        values[it.key] = val;
        toggles[it.key] = val.trim() !== '';
      } else {
        toggles[it.key] = draft?.toggles && Object.prototype.hasOwnProperty.call(draft.toggles, it.key)
          ? Boolean(draft.toggles[it.key])
          : Boolean(it.enabled);
      }
    }
    return { toggles, values };
  };

  const hidePresetTip = () => {
    const tip = $('presetFloatTip');
    if (tip) tip.hidden = true;
  };

  const showPresetTipAt = (anchorEl, headText, descText, preferPlacement = 'auto') => {
    const tip = $('presetFloatTip');
    const shell = $('advConfigDialog')?.querySelector('.dialog-std');
    if (!tip || !shell || !anchorEl) return;
    tip.textContent = '';
    const kv = document.createElement('div');
    kv.className = 'preset-tip-kv';
    kv.textContent = headText;
    const desc = document.createElement('div');
    desc.className = 'preset-tip-desc';
    desc.textContent = descText;
    tip.append(kv, desc);
    tip.hidden = false;

    const shellRect = shell.getBoundingClientRect();
    const aRect = anchorEl.getBoundingClientRect();
    const tipRect = tip.getBoundingClientRect();
    const relTop = aRect.top - shellRect.top;
    const relBottom = aRect.bottom - shellRect.top;
    const placeAbove = preferPlacement === 'above'
      ? relTop >= tipRect.height + 8
      : preferPlacement === 'below'
        ? relBottom + tipRect.height + 8 > shellRect.height
        : relTop >= tipRect.height + 10;
    const top = placeAbove ? relTop - tipRect.height - 6 : relBottom + 6;
    tip.style.top = `${Math.max(6, Math.min(shellRect.height - tipRect.height - 6, Math.round(top)))}px`;
  };

  let openSelectState = null;
  const closePresetSelectMenu = () => {
    const menu = $('presetSelectMenu');
    if (menu) {
      menu.hidden = true;
      menu.textContent = '';
    }
    if (openSelectState?.trigger) {
      openSelectState.trigger.setAttribute('aria-expanded', 'false');
    }
    openSelectState = null;
    hidePresetTip();
  };

  const setSelectBtnValue = (btn, val) => {
    const v = String(val ?? '');
    btn.dataset.value = v;
    const valEl = btn.querySelector('.preset-select-val');
    if (!valEl) return;
    valEl.textContent = v === '' ? t('cfg.presetUnsetOption') : v;
    valEl.classList.toggle('is-unset', v === '');
  };

  const openPresetSelectMenu = (btn, it) => {
    const menu = $('presetSelectMenu');
    const shell = $('advConfigDialog')?.querySelector('.dialog-std');
    if (!menu || !shell || state.busy) return;
    if (openSelectState?.trigger === btn) {
      closePresetSelectMenu();
      return;
    }
    closePresetSelectMenu();
    const isEN = locale === 'en';
    const curVal = String(btn.dataset.value ?? '');
    const baseOpts = Array.isArray(it.options) ? it.options : [];
    const entries = baseOpts.map((o) => ({
      value: o.value,
      label: o.value,
      desc: isEN ? (o.desc_en || o.desc_zh || '') : (o.desc_zh || o.desc_en || ''),
      unset: false,
    }));
    if (curVal !== '' && !entries.some((e) => e.value === curVal)) {
      entries.push({ value: curVal, label: curVal, desc: '', unset: false });
    }
    entries.push({
      value: '',
      label: t('cfg.presetUnsetOption'),
      desc: t('cfg.presetUnsetDesc'),
      unset: true,
    });

    menu.textContent = '';
    const shellRect = shell.getBoundingClientRect();
    const btnRect = btn.getBoundingClientRect();
    const spaceBelow = shellRect.bottom - btnRect.bottom - 10;
    const spaceAbove = btnRect.top - shellRect.top - 10;
    const estHeight = Math.min(184, entries.length * 26 + 8);
    const openUp = spaceBelow < estHeight && spaceAbove > spaceBelow;
    const tipPlacement = openUp ? 'below' : 'above';

    for (const ent of entries) {
      const optBtn = document.createElement('button');
      optBtn.type = 'button';
      optBtn.className = 'preset-select-opt' + (ent.unset ? ' is-unset' : '') + (ent.value === curVal ? ' is-selected' : '');
      optBtn.setAttribute('role', 'option');
      optBtn.setAttribute('aria-selected', ent.value === curVal ? 'true' : 'false');
      optBtn.textContent = ent.label;
      const showOptTip = () => {
        const keyHead = ent.unset
          ? `${it.display_key || it.key}（${ent.label}）`
          : `${it.display_key || it.key} = ${ent.value}`;
        const fallbackDesc = isEN ? (it.desc_en || it.desc_zh || '') : (it.desc_zh || it.desc_en || '');
        showPresetTipAt(btn, keyHead, ent.desc || fallbackDesc, tipPlacement);
      };
      optBtn.addEventListener('mouseenter', showOptTip);
      optBtn.addEventListener('focus', showOptTip);
      optBtn.addEventListener('click', (e) => {
        e.stopPropagation();
        setSelectBtnValue(btn, ent.value);
        closePresetSelectMenu();
        btn.focus();
      });
      menu.appendChild(optBtn);
    }

    menu.style.right = `${Math.max(8, Math.round(shellRect.right - btnRect.right))}px`;
    menu.style.width = `${Math.round(btnRect.width)}px`;
    menu.hidden = false;
    const menuH = menu.getBoundingClientRect().height;
    const top = openUp
      ? Math.max(6, Math.round(btnRect.top - shellRect.top - menuH - 4))
      : Math.min(shellRect.height - menuH - 6, Math.round(btnRect.bottom - shellRect.top + 4));
    menu.style.top = `${top}px`;
    btn.setAttribute('aria-expanded', 'true');
    openSelectState = { trigger: btn, item: it };
  };

  document.addEventListener('mousedown', (e) => {
    if (!openSelectState) return;
    const menu = $('presetSelectMenu');
    if (menu?.contains(e.target) || openSelectState.trigger?.contains(e.target)) return;
    closePresetSelectMenu();
  });

  const renderPresetList = (tg = currentTargetObj()) => {
    const wrap = $('advPresetsWrap');
    const list = $('advPresetsList');
    const titleEl = $('advPresetsTitle');
    if (!wrap || !list) return;
    closePresetSelectMenu();
    const items = getTargetPresets(tg);
    list.innerHTML = '';
    if (!items.length) {
      wrap.hidden = true;
      return;
    }
    wrap.hidden = false;
    if (titleEl) titleEl.textContent = tg?.config_file_label || 'config';
    const effective = readEffectivePresets(tg);
    for (const it of items) {
      const ctrl = it.control || 'switch';
      const isField = ctrl === 'select' || ctrl === 'text';
      const isEN = locale === 'en';
      const descText = isEN ? (it.desc_en || it.desc_zh || '') : (it.desc_zh || it.desc_en || '');
      const row = document.createElement('div');
      row.className = 'preset-row';

      const meta = document.createElement('div');
      meta.className = 'preset-row-meta';
      const keyLabel = it.display_key || it.key;
      const keySpan = document.createElement('span');
      keySpan.className = 'preset-row-key';
      keySpan.textContent = keyLabel;
      meta.appendChild(keySpan);
      if (descText) {
        const descSpan = document.createElement('span');
        descSpan.className = 'preset-row-desc';
        descSpan.textContent = descText;
        meta.appendChild(descSpan);
      }

      const ctrlWrap = document.createElement('div');
      ctrlWrap.className = 'preset-row-ctrl' + (isField ? ' is-field' : '');
      const inputId = `presetCtrl_${it.key.replace(/[^a-zA-Z0-9_-]/g, '_')}`;
      if (ctrl === 'select') {
        const btn = document.createElement('button');
        btn.id = inputId;
        btn.type = 'button';
        btn.className = 'input preset-select-btn';
        btn.dataset.presetKey = it.key;
        btn.dataset.presetControl = 'select';
        btn.setAttribute('aria-haspopup', 'listbox');
        btn.setAttribute('aria-expanded', 'false');
        btn.setAttribute('aria-label', keyLabel);
        btn.disabled = state.busy;
        const valSpan = document.createElement('span');
        valSpan.className = 'preset-select-val';
        const caret = document.createElement('span');
        caret.className = 'preset-select-caret';
        caret.setAttribute('aria-hidden', 'true');
        caret.textContent = '▾';
        btn.append(valSpan, caret);
        setSelectBtnValue(btn, String(effective.values[it.key] ?? ''));
        btn.addEventListener('click', (e) => {
          e.stopPropagation();
          openPresetSelectMenu(btn, it);
        });
        ctrlWrap.appendChild(btn);
      } else if (ctrl === 'text') {
        const inp = document.createElement('input');
        inp.id = inputId;
        inp.type = 'text';
        inp.className = 'input';
        inp.autocomplete = 'off';
        inp.spellcheck = false;
        inp.dataset.presetKey = it.key;
        inp.dataset.presetControl = 'text';
        inp.setAttribute('aria-label', keyLabel);
        inp.placeholder = t('cfg.presetTextPlaceholder');
        inp.value = String(effective.values[it.key] ?? '');
        inp.disabled = state.busy;
        ctrlWrap.appendChild(inp);
      } else {
        const sw = document.createElement('input');
        sw.id = inputId;
        sw.type = 'checkbox';
        sw.setAttribute('role', 'switch');
        sw.className = 'ao-switch';
        sw.dataset.presetKey = it.key;
        sw.dataset.presetControl = 'switch';
        sw.setAttribute('aria-label', keyLabel);
        sw.checked = Boolean(effective.toggles[it.key]);
        sw.disabled = state.busy;
        ctrlWrap.appendChild(sw);
      }

      row.append(meta, ctrlWrap);
      list.appendChild(row);
    }
  };

  const collectDialogPresets = () => {
    const toggles = {};
    const values = {};
    $('advPresetsList')?.querySelectorAll('[data-preset-key]').forEach((el) => {
      const key = el.dataset.presetKey;
      const ctrl = el.dataset.presetControl || 'switch';
      if (ctrl === 'select') {
        const v = String(el.dataset.value ?? '').trim();
        values[key] = v;
        toggles[key] = v !== '';
      } else if (ctrl === 'text') {
        const v = String(el.value || '').trim();
        values[key] = v;
        toggles[key] = v !== '';
      } else {
        toggles[key] = Boolean(el.checked);
      }
    });
    return { toggles, values };
  };

  const hasCustomPresets = (tg = currentTargetObj()) => {
    const items = getTargetPresets(tg);
    if (!items.length) return false;
    const eff = readEffectivePresets(tg);
    return items.some((it) => {
      const ctrl = it.control || 'switch';
      if (ctrl === 'select' || ctrl === 'text') {
        return String(eff.values[it.key] ?? '').trim() !== String(it.default_value ?? '').trim();
      }
      return Boolean(eff.toggles[it.key]) !== Boolean(it.default_on);
    });
  };

  const SUB_MODEL_SLOT_IDS = ['inpOpusModel', 'inpSonnetModel', 'inpHaikuModel'];

  const hasSubModelSlots = () => SUB_MODEL_SLOT_IDS.some((id) => ($(id)?.value || '').trim() !== '');

  const clearSubModelSlots = () => {
    SUB_MODEL_SLOT_IDS.forEach((id) => {
      const el = $(id);
      if (el) el.value = '';
    });
  };

  const maybeClearUntouchedSlotsOnBaseChange = (tg = currentTargetObj()) => {
    if (!tg || (tg.group_id || tg.target_id) !== 'claude' || state.slotsTouched) return;
    const curBase = $('inpBaseURL').value.trim();
    if (state.loadedBaseURL && curBase && !sameBaseURL(state.loadedBaseURL, curBase) && hasSubModelSlots()) {
      clearSubModelSlots();
      updateAdvButton(tg);
    }
  };

  const hasAdvConfig = (tg = currentTargetObj()) => {
    const supportsModelSlots = Boolean(tg && (tg.group_id || tg.target_id) === 'claude');
    return $('inpModel').value.trim() !== ''
      || (supportsModelSlots && hasSubModelSlots())
      || (Boolean(tg && tg.supports_auth_mode) && $('selAuthMode').value !== defaultAuthMode(tg, $('inpBaseURL').value.trim()))
      || hasCustomPresets(tg);
  };
  const syncSaveBtnState = (tg = currentTargetObj()) => {
    const credState = tg?.credential_state || ((tg?.configured && tg?.key_configured) ? 'api_key' : 'unconfigured');
    const hasAPIKey = Boolean(tg?.key_configured) || Boolean(tg?.saved_profile?.has_key);
    const useAPIKeyBtn = $('btnUseAPIKey');
    if (useAPIKeyBtn) {
      useAPIKeyBtn.hidden = !(hasAPIKey && credState !== 'api_key' && !state.dirty);
      useAPIKeyBtn.disabled = state.busy;
    }
    const saveBtn = $('btnSaveCfg');
    if (saveBtn) {
      const makePrimary = !hasAPIKey || state.dirty;
      if (makePrimary) delete saveBtn.dataset.variant;
      else saveBtn.dataset.variant = 'outline';
    }
  };

  const updateAdvButton = (tg = currentTargetObj()) => {
    const checked = hasAdvConfig(tg);
    const btn = $('btnAdvOptions');
    if (btn) btn.classList.toggle('is-customized', checked);
    const tag = $('advCustomTag');
    if (tag) {
      tag.textContent = checked ? ` · ${t('cfg.advCustomized')}` : '';
      tag.hidden = !checked;
    }
    const oauthBtn = $('btnOAuthAdvOptions');
    if (oauthBtn) {
      const oauthChecked = hasCustomPresets(tg);
      oauthBtn.classList.toggle('is-customized', oauthChecked);
      const otag = $('oauthAdvCustomTag');
      if (otag) {
        otag.textContent = oauthChecked ? ` · ${t('cfg.advCustomized')}` : '';
        otag.hidden = !oauthChecked;
      }
    }
    syncSaveBtnState(tg);
  };

  const savePresetsOnlyAction = async (tg, collected) => {
    const lbl = groupLabel(tg);
    await act(t('cfg.presetsSaving', { name: lbl }), async () => {
      const res = await apiPost('/api/presets', {
        target_id: tg.target_id,
        presets: collected.toggles,
        preset_values: collected.values,
      });
      if (res.ok) {
        delete state.presetDraftByTarget[tg.target_id];
        await refresh(false);
        setStatus(t('cfg.presetsSaved', { name: lbl }), 'ok', false);
      } else {
        setStatus(res.title || res.error || t('cfg.presetsFailed'), 'err', true);
      }
    });
  };

  const advDlg = $('advConfigDialog');
  let advSnapshot = null;
  const openAdvDialog = (mode) => {
    if (state.busy) return;
    clearSaveFeedback(true);
    const tg = currentTargetObj();
    const isOAuth = mode === 'oauth';
    state.advMode = isOAuth ? 'oauth' : 'apikey';
    $('advAPIKeyFields').hidden = isOAuth;
    $('btnAdvReset').hidden = false;
    $('btnAdvDone').textContent = isOAuth ? t('cfg.advDone') : t('cfg.advSave');
    if (!isOAuth) {
      maybeClearUntouchedSlotsOnBaseChange(tg);
      updateAuthModeCopy(tg);
      const supportsModelSlots = Boolean(tg && (tg.group_id || tg.target_id) === 'claude');
      $('claudeSlotsDetails').hidden = !supportsModelSlots;
      $('claudeSlotsDetails').open = supportsModelSlots && hasSubModelSlots();
    }
    advSnapshot = isOAuth ? null : {
      model: $('inpModel').value,
      slots: SUB_MODEL_SLOT_IDS.map((id) => $(id)?.value ?? ''),
      authMode: $('selAuthMode').value,
      dirty: state.dirty,
      slotsTouched: state.slotsTouched,
    };
    renderPresetList(tg);
    advDlg.returnValue = '';
    advDlg.showModal();
  };
  $('btnAdvOptions').addEventListener('click', () => openAdvDialog('apikey'));
  $('btnOAuthAdvOptions').addEventListener('click', () => openAdvDialog('oauth'));
  $('btnCloseAdvConfig').addEventListener('click', () => advDlg.close('cancel'));
  advDlg.addEventListener('cancel', (e) => {
    if (openSelectState) {
      e.preventDefault();
      closePresetSelectMenu();
    }
  });
  advDlg.addEventListener('close', () => {
    closePresetSelectMenu();
    if (advDlg.returnValue !== 'done' && advSnapshot) {
      $('inpModel').value = advSnapshot.model;
      SUB_MODEL_SLOT_IDS.forEach((id, i) => {
        const el = $(id);
        if (el) el.value = advSnapshot.slots[i];
      });
      $('selAuthMode').value = advSnapshot.authMode;
      state.dirty = advSnapshot.dirty;
      state.slotsTouched = advSnapshot.slotsTouched;
      const tg = currentTargetObj();
      updateAdvButton(tg);
      updateLaunchButton(tg);
    }
    advSnapshot = null;
  });
  advDlg.querySelector('.dialog-std-body')?.addEventListener('scroll', closePresetSelectMenu);
  $('presetSelectMenu')?.addEventListener('mouseleave', hidePresetTip);
  $('btnAdvDone').addEventListener('click', async () => {
    const tg = currentTargetObj();
    const collected = collectDialogPresets();
    const apikeyFieldsChanged = Boolean(advSnapshot) && (
      $('inpModel').value !== advSnapshot.model
      || SUB_MODEL_SLOT_IDS.some((id, i) => ($(id)?.value ?? '') !== advSnapshot.slots[i])
      || $('selAuthMode').value !== advSnapshot.authMode
    );
    const mode = state.advMode;
    if (tg) state.presetDraftByTarget[tg.target_id] = collected;
    advDlg.close('done');
    if (!tg) return;
    if (mode === 'oauth') {
      await savePresetsOnlyAction(tg, collected);
      return;
    }
    const credState = tg.credential_state || ((tg.configured && tg.key_configured) ? 'api_key' : 'unconfigured');
    const baseInput = $('inpBaseURL').value;
    const hasSavedKey = Boolean(tg.key_configured) || Boolean(tg.saved_profile?.has_key);
    const enteredKey = (state.keyFromVault || state.keyMaskedSaved) ? '' : $('inpAPIKey').value.trim();
    const keyReady = enteredKey !== '' || (hasSavedKey && sameEffectiveBaseURL(state.loadedBaseURL, baseInput, tg));
    if (credState === 'api_key' && effectiveBaseURL(baseInput, tg) !== '' && keyReady) {
      await saveConfigAction({ presetExplicit: true });
      return;
    }
    if (credState !== 'api_key' && !apikeyFieldsChanged && getTargetPresets(tg).length > 0) {
      await savePresetsOnlyAction(tg, collected);
      return;
    }
    if (!hasSubModelSlots()) state.slotsTouched = false;
    state.dirty = true;
    updateAdvButton(tg);
    updateLaunchButton(tg);
  });
  $('btnAdvReset').addEventListener('click', () => {
    const tg = currentTargetObj();
    if (state.advMode === 'apikey') {
      $('inpModel').value = '';
      clearSubModelSlots();
      $('selAuthMode').value = defaultAuthMode(tg, $('inpBaseURL').value.trim());
    }
    const items = getTargetPresets(tg);
    const toggles = {};
    const values = {};
    for (const it of items) {
      const ctrl = it.control || 'switch';
      if (ctrl === 'select' || ctrl === 'text') {
        const defVal = String(it.default_value ?? '');
        values[it.key] = defVal;
        toggles[it.key] = defVal.trim() !== '';
      } else {
        toggles[it.key] = Boolean(it.default_on);
      }
    }
    closePresetSelectMenu();
    $('advPresetsList')?.querySelectorAll('[data-preset-key]').forEach((el) => {
      const key = el.dataset.presetKey;
      const ctrl = el.dataset.presetControl || 'switch';
      if (ctrl === 'select') {
        if (Object.prototype.hasOwnProperty.call(values, key)) {
          setSelectBtnValue(el, values[key]);
        }
      } else if (ctrl === 'text') {
        if (Object.prototype.hasOwnProperty.call(values, key)) el.value = values[key];
      } else if (Object.prototype.hasOwnProperty.call(toggles, key)) {
        el.checked = toggles[key];
      }
    });
  });

  $('btnOfficialLogin').addEventListener('click', () => {
    const tg = currentTargetObj();
    runOfficialLoginAction(Boolean(tg && tg.oauth_configured));
  });
  $('btnUseOAuth')?.addEventListener('click', () => activateAuthMode('oauth'));
  $('btnUseAPIKey')?.addEventListener('click', () => activateAuthMode('api_key'));

  ['inpBaseURL', 'inpModel', 'inpOpusModel', 'inpSonnetModel', 'inpHaikuModel', 'selAuthMode'].forEach((id) => {
    const el = $(id);
    if (!el) return;
    const isSubSlot = SUB_MODEL_SLOT_IDS.includes(id);
    const onMod = () => {
      clearSaveFeedback(true);
      if (id === 'inpBaseURL' && (state.keyFromVault || state.keyMaskedSaved) && !sameEffectiveBaseURL(state.loadedBaseURL, el.value, currentTargetObj())) {
        resetKeyVisibility(true, false);
      }
      if (isSubSlot) state.slotsTouched = true;
      state.dirty = true;
      updateAdvButton();
      updateLaunchButton();
    };
    el.addEventListener('input', onMod);
    el.addEventListener('change', () => {
      if (id === 'inpBaseURL') maybeClearUntouchedSlotsOnBaseChange();
      onMod();
    });
  });

  const keyInp = $('inpAPIKey');
  const onKeyInput = () => {
    clearSaveFeedback(true);
    state.keyMaskedSaved = false;
    state.keyFromVault = false;
    state.dirty = true;
    updateAdvButton();
    updateLaunchButton();
  };
  keyInp.addEventListener('focus', () => {
    if (state.keyMaskedSaved) keyInp.select();
  });
  keyInp.addEventListener('mouseup', (e) => {
    if (state.keyMaskedSaved) e.preventDefault();
  });
  keyInp.addEventListener('keydown', (e) => {
    if (!state.keyMaskedSaved) return;
    if (e.key === 'Backspace' || e.key === 'Delete') {
      keyInp.value = '';
      onKeyInput();
    } else if (e.key.length === 1 && !e.ctrlKey && !e.metaKey && !e.altKey) {
      keyInp.value = '';
      state.keyMaskedSaved = false;
    }
  });
  keyInp.addEventListener('paste', () => {
    if (state.keyMaskedSaved) {
      keyInp.value = '';
      state.keyMaskedSaved = false;
    }
  });
  keyInp.addEventListener('input', onKeyInput);
  keyInp.addEventListener('change', onKeyInput);

  $('btnToggleKeyVis')?.addEventListener('click', async () => {
    if (state.busy || keyFetchPending) return;
    const tg = currentTargetObj();
    if (!tg) return;
    const hasAPIKey = Boolean(tg.key_configured) || Boolean(tg.saved_profile && tg.saved_profile.has_key);
    if (state.keyRevealed) {
      if (state.keyFromVault) {
        const keepMask = hasAPIKey && sameEffectiveBaseURL(state.loadedBaseURL, $('inpBaseURL').value, tg);
        resetKeyVisibility(true, keepMask);
      } else {
        state.keyRevealed = false;
        updateKeyVisUI();
      }
      return;
    }
    if (hasAPIKey && (state.keyMaskedSaved || keyInp.value === '') && sameEffectiveBaseURL(state.loadedBaseURL, $('inpBaseURL').value, tg)) {
      const reqScope = scopeOf(tg);
      const reqTargetId = tg.target_id;
      keyFetchPending = true;
      updateKeyVisUI();
      try {
        const res = await apiPost('/api/profile/key', { target_id: reqTargetId });
        if (state.busy || state.view !== 'main' || scopeOf(currentTargetObj()) !== reqScope || (!state.keyMaskedSaved && keyInp.value !== '') || !sameEffectiveBaseURL(state.loadedBaseURL, $('inpBaseURL').value, currentTargetObj())) {
          return;
        }
        if (res.ok && res.found && res.api_key) {
          keyInp.value = res.api_key;
          state.keyMaskedSaved = false;
          state.keyFromVault = true;
          state.keyRevealed = true;
          updateKeyVisUI();
        } else {
          setStatus(res.title || res.error || t('status.loadKeyFailed'), 'err', false);
        }
      } catch (e) {
        setStatus(t('status.reqFailed', { msg: e.message }), 'err', false);
      } finally {
        keyFetchPending = false;
        updateKeyVisUI();
      }
      return;
    }
    state.keyRevealed = true;
    state.keyFromVault = false;
    updateKeyVisUI();
  });

  const parseAPIResp = async (resp) => {
    const raw = await resp.text();
    let data = null;
    if (raw) {
      try { data = JSON.parse(raw); } catch (_) {}
    }
    if (data && typeof data === 'object') {
      if (data.status === undefined) data.status = resp.status;
      return data;
    }
    return { ok: false, status: resp.status, error: raw ? raw.trim().slice(0, 200) : `HTTP ${resp.status}` };
  };
  const apiGet = async (path, signal) => parseAPIResp(await fetch(path, { credentials: 'same-origin', signal }));
  const apiPost = async (path, body, signal) => parseAPIResp(await fetch(path, {
    method: 'POST',
    credentials: 'same-origin',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify(body || {}),
    signal,
  }));

  const applyVersionPatch = ({ updates, env_states }) => {
    const summary = state.summary;
    for (const [id, update] of Object.entries(updates)) {
      if (summary.components[id]) Object.assign(summary.components[id], update);
    }
    for (const target of summary.targets) {
      if (updates[target.target_id]) Object.assign(target, updates[target.target_id]);
      if (env_states?.[target.target_id]) target.env_state = env_states[target.target_id];
      for (const dep of [...target.required_deps, ...target.recommended_deps]) {
        if (updates[dep.id]) Object.assign(dep, updates[dep.id]);
      }
    }
  };

  const refresh = async (componentsOnly = false) => {
    const seq = ++state.inspectSeq;
    const previousPatch = state.versionPatch;
    try {
      const url = componentsOnly ? '/api/inspect?components_only=1' : '/api/inspect';
      const data = await apiGet(url);
      if (seq !== state.inspectSeq) return;
      if (data.ok && data.summary) {
        state.lastInspectAt = Date.now();
        state.inventoryID = data.inventory_id;
        if (componentsOnly) {
          state.summary.components = data.summary.components;
          state.summary.installed_env = data.summary.installed_env;
          for (const item of data.summary.targets) {
            const target = state.summary.targets.find((entry) => entry.target_id === item.target_id);
            if (!target) continue;
            for (const key of ['installed', 'managed', 'version', 'latest_version', 'update_available',
              'confirmed_latest', 'location', 'env_state', 'can_launch', 'required_deps', 'recommended_deps']) {
              target[key] = item[key];
            }
          }
        } else {
          state.summary = data.summary;
        }
        if (state.versionPatch !== previousPatch && state.versionPatch?.inventory_id === state.inventoryID) {
          applyVersionPatch(state.versionPatch);
        }
        state.lastProxySig = extractProxySig(data);
        if (data.summary.locale) {
          const nextLoc = data.summary.locale === 'en' ? 'en' : 'zh-CN';
          if (nextLoc !== locale) {
            clearSaveFeedback(true);
            locale = nextLoc;
            applyStaticI18n();
            updateAuthModeCopy();
            setSelfUpdate(state.updateVersion, state.updateReady);
          }
        }
        if (localOp) {
          return true;
        }
        render();
        return true;
      }
    } catch (_) {}
    return false;
  };

  const refreshUpdatesOnly = async () => {
    state.updateRequest?.abort();
    const request = new AbortController();
    state.updateRequest = request;
    try {
      const data = await apiGet('/api/inspect?updates_only=1', request.signal);
      if (request.signal.aborted || exiting || !data.ok || data.inventory_id !== state.inventoryID) return;
      state.versionPatch = data;
      applyVersionPatch(data);
    } catch (_) {
      if (!request.signal.aborted) {
        for (const component of Object.values(state.summary.components)) {
          if (component.installed && component.dynamic_remote) component.update_failed = true;
        }
      }
    } finally {
      if (state.updateRequest === request) {
        state.updateRequest = null;
        if (!request.signal.aborted && !exiting && !state.busy) {
          const target = currentTargetObj();
          if (target) renderEnvCard(target);
          if ($('compDetailDialog').open) renderCompDetailDialog();
        }
      }
    }
  };

  const parseOrigin = (raw) => {
    const s = String(raw || '').trim();
    if (!s) return '';
    try {
      const u = new URL(s);
      if ((u.protocol !== 'http:' && u.protocol !== 'https:') || u.username || u.password || !u.hostname) return '';
      return u.origin.toLowerCase();
    } catch (_) {
      return '';
    }
  };

  const defaultAuthMode = (tg, raw) => {
    const gid = tg?.group_id || tg?.target_id || '';
    if (gid === 'antigravity') return 'x_api_key';
    const s = String(raw || '').trim();
    if (!s) return 'x_api_key';
    try {
      const u = new URL(s.includes('://') ? s : 'https://' + s);
      if (u.hostname && u.hostname.toLowerCase() !== 'api.anthropic.com') return 'bearer';
    } catch (_) {}
    return 'x_api_key';
  };

  const sameBaseURL = (a, b) => {
    const oa = parseOrigin(a);
    const ob = parseOrigin(b);
    if (oa && ob) return oa === ob;
    const na = String(a || '').trim().replace(/\/+$/, '').toLowerCase();
    const nb = String(b || '').trim().replace(/\/+$/, '').toLowerCase();
    return na !== '' && na === nb;
  };
  const effectiveBaseURL = (raw, tg = currentTargetObj()) =>
    String(raw || '').trim() || String(tg?.default_base_url || '').trim();
  const sameEffectiveBaseURL = (a, b, tg = currentTargetObj()) =>
    sameBaseURL(effectiveBaseURL(a, tg), effectiveBaseURL(b, tg));

  const readConfigForm = (tg, { presetExplicit = false } = {}) => {
    maybeClearUntouchedSlotsOnBaseChange(tg);
    const gid = tg.group_id || tg.target_id;
    const payload = {
      target_id: tg.target_id,
      base_url: $('inpBaseURL').value.trim(),
      api_key: (state.keyFromVault || state.keyMaskedSaved) ? '' : $('inpAPIKey').value.trim(),
      model: $('inpModel').value.trim(),
    };
    if (gid === 'claude') {
      payload.opus_model = $('inpOpusModel').value.trim();
      payload.sonnet_model = $('inpSonnetModel').value.trim();
      payload.haiku_model = $('inpHaikuModel').value.trim();
    }
    if (tg.supports_auth_mode) {
      payload.auth_mode = $('selAuthMode').value || defaultAuthMode(tg, payload.base_url);
    }
    if (getTargetPresets(tg).length > 0) {
      const eff = readEffectivePresets(tg);
      payload.presets = eff.toggles;
      if (presetExplicit || Boolean(state.presetDraftByTarget[tg.target_id])) {
        payload.preset_values = eff.values;
        payload.preset_explicit = true;
      }
    }
    return payload;
  };

  // Diagnostic result dialog
  const diagDlg = $('diagDialog');
  $('btnCloseDiag').addEventListener('click', () => { if (!state.diagTesting) diagDlg.close(); });
  diagDlg.addEventListener('cancel', (e) => { if (state.diagTesting) e.preventDefault(); });

  const showDiagLoading = () => {
    const banner = $('diagBanner');
    banner.className = 'diag-banner busy';
    banner.textContent = '';
    const sp = document.createElement('span');
    sp.className = 'ao-spinner sm';
    sp.setAttribute('aria-hidden', 'true');
    banner.append(sp, document.createTextNode(t('diag.bannerTesting')));
    $('diagLiveLog').textContent = '';
    $('diagLiveLog').hidden = false;
    $('diagResultBody').hidden = true;
    $('btnCloseDiag').disabled = true;
    if ($('diagAuditWrap')) $('diagAuditWrap').hidden = true;
    state.auditDiagCtx = null;
    if (!diagDlg.open) diagDlg.showModal();
  };

  const showDiagDialog = (res) => {
    $('diagLiveLog').hidden = true;
    $('diagResultBody').hidden = false;
    $('btnCloseDiag').disabled = false;
    const banner = $('diagBanner');
    if (res.chat_ok) {
      banner.className = 'diag-banner ok';
      banner.textContent = t('diag.bannerOk');
    } else if (res.gateway_ok === false) {
      banner.className = 'diag-banner err';
      const errDetail = res.chat_status_code > 0
        ? `${t('status.connFailed')} (HTTP ${res.chat_status_code})`
        : t('status.connFailed');
      banner.textContent = '✕ ' + errDetail;
    } else {
      banner.className = 'diag-banner warn';
      const statusText = res.chat_status_code > 0
        ? t('diag.bannerWarnHttp', { code: res.chat_status_code })
        : t('diag.bannerWarnChat');
      banner.textContent = res.quota_likely
        ? t('diag.bannerQuota', { base: statusText })
        : statusText;
    }

    $('diagAddr').textContent = res.base_url || '';
    const diagGid = currentTargetObj()?.group_id || currentTargetObj()?.target_id || '';
    const authLabel = res.auth_mode === 'bearer'
      ? 'Bearer'
      : (res.auth_mode === 'x_api_key' ? (diagGid === 'antigravity' ? 'x-goog-api-key' : 'x-api-key') : (res.auth_mode || ''));
    const parts = [t('diag.latency', { ms: res.latency_ms ?? 0 })];
    if (authLabel) parts.push(t('diag.auth', { auth: authLabel }));
    if (res.url_corrected) parts.push(t('diag.urlCorrected'));
    $('diagAddrSub').textContent = parts.join(' · ');

    const testedModel = res.tested_model || res.model || '';
    if (res.chat_ok) {
      $('diagReplyLabel').textContent = t('diag.replyLabel');
      const replyRaw = res.reply_text || res.reply || '';
      $('diagReply').textContent = locale === 'en' ? `"${replyRaw}"` : `“${replyRaw}”`;
    } else {
      $('diagReplyLabel').textContent = t('diag.errReplyLabel');
      $('diagReply').textContent = res.chat_error || t('diag.noUpstreamErr');
    }
    $('diagReplySub').textContent = testedModel ? t('diag.testedModel', { model: testedModel }) : '';

    const models = res.models || [];
    const total = res.model_count || models.length;
    const chipsBox = $('diagModels');
    chipsBox.innerHTML = '';
    const tg = currentTargetObj();
    const canAudit = Boolean(res.ok && res.chat_ok === true);
    state.auditDiagCtx = canAudit ? {
      target_id: tg?.target_id || '',
      base_url: res.base_url || $('inpBaseURL').value.trim(),
      auth_mode: res.auth_mode || $('selAuthMode').value || '',
      models: models.slice(),
      tested_model: testedModel,
    } : null;
    if ($('diagAuditWrap')) $('diagAuditWrap').hidden = !canAudit;
    const activeModel = $('inpModel').value.trim() || testedModel;
    if (models.length > 0) {
      $('diagModelsLabel').textContent = t('diag.modelsCount', { total });
      for (const m of models) {
        const chip = document.createElement('button');
        chip.type = 'button';
        chip.className = 'model-chip' + (m === activeModel ? ' is-current' : '');
        chip.textContent = m;
        chip.addEventListener('click', () => {
          $('inpModel').value = m;
          state.dirty = true;
          updateAdvButton();
          updateLaunchButton();
          diagDlg.close();
          setStatus(t('status.modelFilled', { model: m }), 'ok', false);
        });
        chipsBox.appendChild(chip);
      }
    } else {
      $('diagModelsLabel').textContent = t('diag.modelsLabel');
      const empty = document.createElement('span');
      empty.className = 'muted-xs';
      empty.textContent = testedModel ? t('diag.noModelsTested', { model: testedModel }) : t('diag.noModels');
      chipsBox.appendChild(empty);
    }
    if (!diagDlg.open) diagDlg.showModal();
  };

  const showDiagErrorDialog = (res, baseURL) => {
    $('diagLiveLog').hidden = true;
    $('diagResultBody').hidden = false;
    $('btnCloseDiag').disabled = false;
    if ($('diagAuditWrap')) $('diagAuditWrap').hidden = true;
    state.auditDiagCtx = null;
    const banner = $('diagBanner');
    banner.className = 'diag-banner err';
    banner.textContent = '✕ ' + (res.title || res.error || t('status.connFailed'));

    $('diagAddr').textContent = baseURL || '';
    $('diagAddrSub').textContent = t('diag.errAddrSub');

    $('diagReplyLabel').textContent = t('diag.errCauseLabel');
    $('diagReply').textContent = res.cause || res.error || t('diag.noUpstreamErr');
    $('diagReplySub').textContent = '';

    const chipsBox = $('diagModels');
    chipsBox.innerHTML = '';
    const fixes = Array.isArray(res.fix) ? res.fix.filter(Boolean) : [];
    $('diagModelsLabel').textContent = fixes.length > 0 ? t('diag.errFixSteps') : t('diag.errFixDefaultLabel');
    if (fixes.length > 0) {
      const ul = document.createElement('div');
      ul.className = 'diag-fix-list';
      for (const f of fixes) {
        const line = document.createElement('div');
        line.textContent = '• ' + f;
        ul.appendChild(line);
      }
      chipsBox.appendChild(ul);
    } else {
      const empty = document.createElement('span');
      empty.className = 'muted-xs';
      empty.textContent = t('diag.errFixDefaultText');
      chipsBox.appendChild(empty);
    }
    if (!diagDlg.open) diagDlg.showModal();
  };

  // Link & Protocol Audit Workbench (#auditDialog)
  const auditDlg = $('auditDialog');
  let auditAbortCtrl = null;
  const SVG_DROP_TAGS = new Set(['script', 'foreignobject', 'iframe', 'object', 'embed', 'link', 'meta', 'base', 'applet']);
  const mkEl = (tag, cls, txt) => {
    const e = document.createElement(tag);
    if (cls) e.className = cls;
    if (txt != null) e.textContent = txt;
    return e;
  };
  const sanitizePelicanSVG = (raw) => {
    if (!raw || typeof raw !== 'string') return '';
    const doc = new DOMParser().parseFromString(raw.trim(), 'image/svg+xml');
    const root = doc && !doc.querySelector('parsererror') ? doc.documentElement : null;
    if (!root || String(root.localName || '').toLowerCase() !== 'svg') return '';
    const scrubNode = (el) => {
      for (const child of Array.from(el.children || [])) {
        const tag = String(child.localName || '').toLowerCase();
        if (SVG_DROP_TAGS.has(tag)) { child.remove(); continue; }
        if (tag === 'style') {
          child.textContent = (child.textContent || '').replace(/@import[^;]*;?/gi, '').replace(/url\s*\(\s*(['"]?)(?!#)[^)]*\1\s*\)/gi, 'none');
        }
        scrubNode(child);
      }
      for (const attr of Array.from(el.attributes || [])) {
        const lk = attr.name.toLowerCase();
        const val = String(attr.value || '').trim();
        if (lk.startsWith('on') || /(?:javascript:|vbscript:|https?:|\/\/)/i.test(val)) {
          el.removeAttribute(attr.name);
          continue;
        }
        if ((lk === 'href' || lk === 'xlink:href') && !val.startsWith('#')) {
          el.removeAttribute(attr.name);
          continue;
        }
        if (/url\s*\(/i.test(val) && !/^url\(\s*#[-A-Za-z0-9_:]+\s*\)$/i.test(val)) {
          el.removeAttribute(attr.name);
        }
      }
    };
    scrubNode(root);
    if (!root.getAttribute('viewBox')) {
      const pw = parseFloat(root.getAttribute('width') || '');
      const ph = parseFloat(root.getAttribute('height') || '');
      root.setAttribute('viewBox', (pw > 0 && ph > 0) ? `0 0 ${pw} ${ph}` : '0 0 420 260');
    }
    root.setAttribute('width', '100%');
    root.setAttribute('height', '100%');
    root.setAttribute('preserveAspectRatio', 'xMidYMid meet');
    return new XMLSerializer().serializeToString(root);
  };
  const renderPelicanSandbox = (svgMarkup) => {
    const clean = sanitizePelicanSVG(svgMarkup);
    if (!clean) {
      $('auditPelicanCanvas').replaceChildren(mkEl('span', 'muted-xs', t('audit.pelicanInvalid')));
      return false;
    }
    const iframe = document.createElement('iframe');
    iframe.className = 'pelican-frame';
    iframe.setAttribute('sandbox', '');
    iframe.setAttribute('referrerpolicy', 'no-referrer');
    iframe.srcdoc = `<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; img-src data:;"><style>html,body{margin:0;width:100%;height:100%;display:grid;place-items:center;overflow:hidden;background:#fff}svg{max-width:100%;max-height:100%;display:block}</style></head><body>${clean}</body></html>`;
    $('auditPelicanCanvas').replaceChildren(iframe);
    return true;
  };

  const AUDIT_CHECKS = [
    { id: 'handshake', nameKey: 'audit.chkHandshakeName', descKey: 'audit.chkHandshakeDesc' },
    { id: 'concurrency', nameKey: 'audit.chkConcurrencyName', descKey: 'audit.chkConcurrencyDesc' },
    { id: 'input_bloat', nameKey: 'audit.chkInputName', descKey: 'audit.chkInputDesc' },
    { id: 'model_echo', nameKey: 'audit.chkModelEchoName', descKey: 'audit.chkModelEchoDesc' },
    { id: 'system_tool', nameKey: 'audit.chkSysToolName', descKey: 'audit.chkSysToolDesc' },
    { id: 'vision', nameKey: 'audit.chkVisionName', descKey: 'audit.chkVisionDesc' },
    { id: 'streaming', nameKey: 'audit.chkStreamName', descKey: 'audit.chkStreamDesc' },
    { id: 'billing_speed', nameKey: 'audit.chkSpeedName', descKey: 'audit.chkSpeedDesc' },
    { id: 'candy', nameKey: 'audit.chkCandyName', descKey: 'audit.chkCandyDesc' },
    { id: 'pelican_svg', nameKey: 'audit.chkPelicanName', descKey: 'audit.chkPelicanDesc' },
  ];

  const formatEffortLabel = (raw) => {
    const v = String(raw || '').toLowerCase();
    if (!v) return t('audit.effortDefaultWord');
    if (v === 'xhigh') return 'XHigh';
    return v.charAt(0).toUpperCase() + v.slice(1);
  };

  const evalAuditCheckItem = (chk, rep, byId, pelicanRendered = true) => {
    const skipped = Array.isArray(rep.skipped_probes) && rep.skipped_probes.length > 0;
    const pelicanProbeFailed = Boolean(byId.pelican_svg && !rep.stream?.used_stream && !rep.stream?.latency_ms);
    const fmtFinding = (f) => (f.title && f.detail ? `${f.title}：${f.detail}` : (f.detail || f.title || ''));
    const statusFromFinding = (f) => (f.severity === 'error' ? 'fail' : 'warn');
    switch (chk.id) {
      case 'handshake': {
        const f = byId.handshake;
        if (f) return { status: statusFromFinding(f), detail: fmtFinding(f) };
        const hs = rep.handshake || {};
        if (hs.reused) return { status: 'pass', detail: t('audit.chkHandshakeReused') };
        const total = (hs.dns_ms || 0) + (hs.tcp_ms || 0) + (hs.tls_ms || 0);
        return { status: 'pass', detail: t('audit.chkHandshakeOk', { total, dns: hs.dns_ms || 0, tcp: hs.tcp_ms || 0, tls: hs.tls_ms || 0 }) };
      }
      case 'concurrency': {
        const f = byId.auth || byId.quota || byId.concurrency;
        if (f) return { status: statusFromFinding(f), detail: fmtFinding(f) };
        const c = rep.concurrency || {};
        return { status: 'pass', detail: t('audit.chkConcurrencyOk', { ok: c.succeeded || 0, total: c.total || 5, min: c.min_ms || 0, max: c.max_ms || 0 }) };
      }
      case 'input_bloat': {
        if (skipped) return { status: 'skip', detail: t('audit.chkSkippedDetail') };
        const f = byId.input_bloat;
        if (f) return { status: statusFromFinding(f), detail: fmtFinding(f) };
        const toks = rep.concurrency?.base_input_tokens || 0;
        const builtinTools = rep.concurrency?.builtin_tool_input_tokens || 0;
        if (builtinTools > 0 && builtinTools < toks) {
          return {
            status: 'pass',
            detail: t('audit.chkInputOkWithTools', { prompt: toks - builtinTools, tools: builtinTools, total: toks }),
          };
        }
        return { status: 'pass', detail: toks > 0 ? t('audit.chkInputOk', { tokens: toks }) : t('audit.chkInputOkNoUsage') };
      }
      case 'model_echo': {
        if (skipped) return { status: 'skip', detail: t('audit.chkSkippedDetail') };
        const f = byId.model_echo;
        if (f) return { status: statusFromFinding(f), detail: fmtFinding(f) };
        if (rep.returned_model) return { status: 'pass', detail: t('audit.chkModelEchoOk', { model: rep.returned_model }) };
        return { status: 'skip', detail: t('audit.chkModelEchoNone') };
      }
      case 'system_tool': {
        if (skipped) return { status: 'skip', detail: t('audit.chkSkippedDetail') };
        const f = byId.system_tool;
        if (f) return { status: statusFromFinding(f), detail: fmtFinding(f) };
        return { status: 'pass', detail: t('audit.chkSysToolOk') };
      }
      case 'vision': {
        if (skipped) return { status: 'skip', detail: t('audit.chkSkippedDetail') };
        const f = byId.vision;
        if (f) return { status: statusFromFinding(f), detail: fmtFinding(f) };
        return { status: 'pass', detail: t('audit.chkVisionOk') };
      }
      case 'streaming': {
        if (skipped) return { status: 'skip', detail: t('audit.chkSkippedDetail') };
        if (pelicanProbeFailed) return { status: 'skip', detail: t('audit.chkPelicanDepSkipped') };
        const f = byId.streaming;
        if (f) return { status: statusFromFinding(f), detail: fmtFinding(f) };
        const st = rep.stream || {};
        return { status: 'pass', detail: t('audit.chkStreamOk', { chunks: st.content_chunks || 0, stall: st.max_stall_ms || 0 }) };
      }
      case 'billing_speed': {
        if (skipped) return { status: 'skip', detail: t('audit.chkSkippedDetail') };
        if (pelicanProbeFailed) return { status: 'skip', detail: t('audit.chkPelicanDepSkipped') };
        const f = byId.billing_speed;
        if (f) return { status: statusFromFinding(f), detail: fmtFinding(f) };
        const st = rep.stream || {};
        if ((st.reasoning_tokens || 0) > 0) {
          return {
            status: 'pass',
            detail: t('audit.chkSpeedOkThink', {
              ttft: st.true_ttft_ms || 0,
              tps: st.tokens_per_sec || 0,
              cps: st.chars_per_sec || 0,
              rtok: st.reasoning_tokens || 0,
              otok: st.output_tokens || 0,
            }),
          };
        }
        return { status: 'pass', detail: t('audit.chkSpeedOk', { ttft: st.true_ttft_ms || 0, tps: st.tokens_per_sec || 0, cps: st.chars_per_sec || 0 }) };
      }
      case 'candy': {
        if (skipped) return { status: 'skip', detail: t('audit.chkSkippedDetail') };
        const f = byId.candy;
        if (f) return { status: statusFromFinding(f), detail: fmtFinding(f) };
        const c = rep.candy || {};
        const base = (c.reasoning_tokens || 0) > 0
          ? t('audit.chkCandyOkThink', { ms: c.latency_ms || 0, rtok: c.reasoning_tokens || 0 })
          : t('audit.chkCandyOk', { ms: c.latency_ms || 0 });
        const excerpt = c.answer_excerpt ? t('audit.chkCandyExcerpt', { text: c.answer_excerpt }) : '';
        return { status: 'pass', detail: base + excerpt };
      }
      case 'pelican_svg': {
        if (skipped) return { status: 'skip', detail: t('audit.chkSkippedDetail') };
        const f = byId.pelican_svg;
        if (f) return { status: statusFromFinding(f), detail: fmtFinding(f) };
        if (rep.pelican_valid && pelicanRendered) {
          const bytes = new TextEncoder().encode(rep.pelican_svg || '').length;
          return {
            status: 'pass',
            detail: rep.pelican_animated ? t('audit.chkPelicanOkAnim', { bytes }) : t('audit.chkPelicanOkStatic', { bytes }),
          };
        }
        return { status: 'warn', detail: t('audit.pelicanInvalid') };
      }
      default:
        return { status: 'pass', detail: '' };
    }
  };

  const renderAuditChecks = (mode, rep = null, completedSet = null, pelicanRendered = true) => {
    const box = $('auditChecksList');
    if (!box) return;
    box.replaceChildren();
    const byId = {};
    if (rep && Array.isArray(rep.findings)) {
      for (const f of rep.findings) {
        if (f?.id && !byId[f.id]) byId[f.id] = f;
      }
    }
    const badgeKeyMap = {
      idle: 'audit.stIdle',
      running: 'audit.stRunning',
      pass: 'audit.stPass',
      warn: 'audit.stWarn',
      fail: 'audit.stFail',
      skip: 'audit.stSkip',
    };
    for (const chk of AUDIT_CHECKS) {
      let status = mode;
      let detail = t(chk.descKey);
      if (rep && (!completedSet || completedSet.has(chk.id))) {
        ({ status, detail } = evalAuditCheckItem(chk, rep, byId, pelicanRendered));
      } else if (mode === 'progress') {
        status = 'running';
      }
      const item = mkEl('div', `audit-check-item is-${status}`);
      const head = mkEl('div', 'audit-check-head');
      head.append(
        mkEl('span', 'audit-check-name', t(chk.nameKey)),
        mkEl('span', 'audit-check-badge', t(badgeKeyMap[status] || 'audit.stIdle')),
      );
      item.append(head, mkEl('div', 'audit-check-detail', detail));
      box.appendChild(item);
    }
  };

  const renderAuditPelican = (rep) => {
    const skipped = Array.isArray(rep?.skipped_probes) && rep.skipped_probes.length > 0;
    if (rep?.pelican_valid) {
      const rendered = Boolean($('auditPelicanCanvas').querySelector('iframe')) || renderPelicanSandbox(rep.pelican_svg);
      if (rendered) {
        const parts = [rep.pelican_animated ? t('audit.pelicanMetaAnim') : t('audit.pelicanMetaStatic')];
        if ((rep.stream?.reasoning_tokens || 0) > 0) parts.push(t('audit.pelicanMetaThink', { tokens: rep.stream.reasoning_tokens }));
        setPelicanMeta(parts.join(' · '), 'is-pass');
        return true;
      }
    }
    if (skipped) {
      setPelicanMeta(t('audit.stSkip'));
      $('auditPelicanCanvas').replaceChildren(mkEl('span', 'muted-xs', t('audit.pelicanSkipped')));
    } else {
      setPelicanMeta(t('audit.pelicanMetaInvalid'), 'is-warn');
      $('auditPelicanCanvas').replaceChildren(mkEl('span', 'muted-xs', t('audit.pelicanInvalid')));
    }
    return false;
  };

  const renderAuditProgress = (upd) => {
    if (!upd || !upd.report || !state.auditRunning || !$('auditDialog')?.open) return;
    if (state.auditRunID && upd.run_id !== state.auditRunID) return;
    const completedSet = new Set(Array.isArray(upd.completed_checks) ? upd.completed_checks : []);
    if (completedSet.size < state.auditDone) return;
    state.auditDone = completedSet.size;
    const pelicanRendered = completedSet.has('pelican_svg') ? renderAuditPelican(upd.report) : true;
    renderAuditChecks('progress', upd.report, completedSet, pelicanRendered);
    const sub = $('auditDiagSub');
    if (sub) {
      sub.textContent = t('audit.progressLive', { done: completedSet.size, total: AUDIT_CHECKS.length });
      sub.hidden = false;
    }
  };

  const setPelicanMeta = (text = '', cls = '') => {
    const el = $('auditPelicanMeta');
    if (!el) return;
    if (!text) {
      el.hidden = true;
      el.textContent = '';
      el.className = 'audit-pelican-meta';
      return;
    }
    el.hidden = false;
    el.textContent = text;
    el.className = 'audit-pelican-meta' + (cls ? ' ' + cls : '');
  };

  const resetAuditView = () => {
    state.lastAuditSummary = '';
    const diag = $('auditDiagArea');
    diag.className = 'audit-diag is-idle';
    $('auditDiagHead').textContent = t('audit.idleTitle');
    $('auditDiagSub').textContent = t('audit.idleSummary');
    $('auditDiagSub').hidden = false;
    renderAuditChecks('idle');
    setPelicanMeta();
    $('auditPelicanCanvas').replaceChildren(mkEl('span', 'muted-xs', t('audit.pelicanEmpty')));
    $('btnAuditCopyAI').hidden = true;
    $('btnAuditCancel').hidden = true;
  };

  const renderAuditReport = (rep) => {
    state.lastAuditSummary = rep.ai_summary_text || '';
    $('btnAuditCopyAI').hidden = !state.lastAuditSummary;
    const pelicanRendered = renderAuditPelican(rep);
    renderAuditChecks('report', rep, null, pelicanRendered);
    const renderFailed = Boolean(rep.pelican_valid && !pelicanRendered);
    const passed = Boolean(rep.all_passed && !renderFailed);
    const issueCount = (rep.findings || []).length + (renderFailed ? 1 : 0);
    const diag = $('auditDiagArea');
    const head = $('auditDiagHead');
    if (passed) {
      diag.className = 'audit-diag is-pass';
      const dot = mkEl('span', 'status-dot');
      dot.setAttribute('aria-hidden', 'true');
      head.replaceChildren(dot, document.createTextNode(t('audit.allPass', { ttft: rep.stream?.true_ttft_ms || 0, tps: rep.stream?.tokens_per_sec || 0 })));
    } else {
      const hasErr = (rep.findings || []).some((f) => f.severity === 'error');
      diag.className = 'audit-diag ' + (hasErr ? 'is-fail' : 'is-warn');
      const dot = mkEl('span', 'status-dot ' + (hasErr ? 'err' : 'warn'));
      dot.setAttribute('aria-hidden', 'true');
      head.replaceChildren(dot, document.createTextNode(t('audit.issuesHead', { count: issueCount })));
    }
    const skipped = Array.isArray(rep.skipped_probes) && rep.skipped_probes.length > 0;
    const sub = $('auditDiagSub');
    if (!skipped && rep.reasoning_effort) {
      const eff = rep.effective_effort || '';
      sub.textContent = eff !== rep.reasoning_effort
        ? t('audit.effortFallback', { requested: formatEffortLabel(rep.reasoning_effort), effective: formatEffortLabel(eff) })
        : t('audit.effortApplied', { effort: formatEffortLabel(eff) });
      sub.hidden = false;
    } else {
      sub.hidden = true;
    }
    return { passed, issueCount };
  };

  const openAuditModal = () => {
    const ctx = state.auditDiagCtx;
    if (!ctx || state.busy) return;
    if (diagDlg.open) diagDlg.close();
    const sel = $('selAuditModel');
    sel.innerHTML = '';
    const curInp = $('inpModel').value.trim();
    const list = [];
    const pushUniq = (m) => { const v = String(m || '').trim(); if (v && !list.includes(v)) list.push(v); };
    pushUniq(curInp);
    for (const m of (ctx.models || [])) pushUniq(m);
    pushUniq(ctx.tested_model);
    for (const m of list) {
      const opt = document.createElement('option');
      opt.value = m;
      opt.textContent = m;
      sel.appendChild(opt);
    }
    sel.value = curInp || ctx.tested_model || list[0] || '';
    if ($('selAuditEffort')) $('selAuditEffort').value = '';
    resetAuditView();
    state.auditZoomMax = false;
    auditDlg.classList.remove('is-max');
    $('btnAuditZoom').innerHTML = ZOOM_MAX_SVG;
    if (isNative) {
      postNative('window_audit');
    } else if (window.outerWidth <= 600 && window.outerHeight <= 680) {
      state.auditAppOrigSize = [window.outerWidth, window.outerHeight];
      try { window.resizeTo(1040, 760); } catch (_) {}
    }
    auditDlg.showModal();
  };

  $('btnOpenAudit')?.addEventListener('click', openAuditModal);
  $('auditDragBar')?.addEventListener('mousedown', (e) => {
    if (!isNative || e.button !== 0 || e.target.closest('button, select, input, label, a, summary')) return;
    e.preventDefault();
    postNative('drag');
  });
  $('btnAuditZoom')?.addEventListener('click', () => {
    state.auditZoomMax = !state.auditZoomMax;
    auditDlg.classList.toggle('is-max', state.auditZoomMax);
    $('btnAuditZoom').innerHTML = state.auditZoomMax ? ZOOM_RESTORE_SVG : ZOOM_MAX_SVG;
    if (isNative) postNative(state.auditZoomMax ? 'window_audit_max' : 'window_audit');
  });
  $('btnCloseAudit')?.addEventListener('click', () => auditDlg.close());
  $('btnAuditCancel')?.addEventListener('click', () => { if (auditAbortCtrl) auditAbortCtrl.abort(); });
  auditDlg?.addEventListener('close', () => {
    if (auditAbortCtrl) { auditAbortCtrl.abort(); auditAbortCtrl = null; }
    state.auditZoomMax = false;
    auditDlg.classList.remove('is-max');
    if (isNative) {
      postNative('window_compact');
    } else if (state.auditAppOrigSize) {
      const [ow, oh] = state.auditAppOrigSize;
      state.auditAppOrigSize = null;
      try { window.resizeTo(ow, oh); } catch (_) {}
    }
  });
  $('btnAuditCopyAI')?.addEventListener('click', async () => {
    if (!state.lastAuditSummary) return;
    const btn = $('btnAuditCopyAI');
    if (await copyText(state.lastAuditSummary)) {
      btn.textContent = t('audit.copiedBtn');
      setTimeout(() => { btn.textContent = t('audit.copyAIBtn'); }, 1600);
    }
  });
  $('btnRunAudit')?.addEventListener('click', async () => {
    const tg = currentTargetObj();
    if (!tg || state.busy) return;
    const model = $('selAuditModel').value.trim();
    const reasoningEffort = $('selAuditEffort')?.value || '';
    const form = readConfigForm(tg);
    const runID = `audit-${Date.now()}-${Math.random().toString(36).slice(2, 7)}`;
    const payload = {
      target_id: state.auditDiagCtx?.target_id || form.target_id,
      base_url: state.auditDiagCtx?.base_url || form.base_url,
      api_key: form.api_key,
      model: model || state.auditDiagCtx?.tested_model || form.model,
      auth_mode: state.auditDiagCtx?.auth_mode || form.auth_mode,
      reasoning_effort: reasoningEffort,
      run_id: runID,
    };
    auditAbortCtrl = new AbortController();
    await runLocalOp(t('audit.runningTitle', { model: payload.model }), async () => {
      state.auditRunning = true;
      state.auditRunID = runID;
      state.auditDone = 0;
      $('btnAuditCancel').hidden = false;
      $('btnAuditCopyAI').hidden = true;
      setBtnLoading($('btnRunAudit'), t('audit.runningBtn'));
      const diag = $('auditDiagArea');
      diag.className = 'audit-diag is-idle';
      setPelicanMeta(t('audit.stRunning'));
      $('auditPelicanCanvas').replaceChildren(mkEl('span', 'muted-xs', t('audit.pelicanRunning')));
      renderAuditChecks('running');
      $('auditDiagHead').textContent = '';
      const sp = document.createElement('span');
      sp.className = 'ao-spinner sm';
      $('auditDiagHead').append(sp, document.createTextNode(t('audit.runningTitle', { model: payload.model })));
      $('auditDiagSub').textContent = t('audit.runningSub');
      $('auditDiagSub').hidden = false;
      try {
        const res = await apiPost('/api/audit', payload, auditAbortCtrl.signal);
        if (res.ok && res.report) {
          const { passed, issueCount } = renderAuditReport(res.report);
          setStatus(passed ? t('audit.allPass', { ttft: res.report.stream?.true_ttft_ms || 0, tps: res.report.stream?.tokens_per_sec || 0 }) : t('audit.issuesHead', { count: issueCount }), passed ? 'ok' : 'warn', false);
        } else {
          diag.className = 'audit-diag is-fail';
          const errDot = mkEl('span', 'status-dot err');
          errDot.setAttribute('aria-hidden', 'true');
          $('auditDiagHead').replaceChildren(errDot, document.createTextNode(res.title || t('audit.errTitle')));
          $('auditDiagSub').textContent = res.cause || res.error || t('diag.noUpstreamErr');
          $('auditDiagSub').hidden = false;
          setPelicanMeta();
          $('auditPelicanCanvas').replaceChildren(mkEl('span', 'muted-xs', t('audit.pelicanEmpty')));
          renderAuditChecks('idle');
          setStatus(res.title || res.error || t('audit.errTitle'), 'err', true);
        }
      } catch (e) {
        setPelicanMeta();
        $('auditPelicanCanvas').replaceChildren(mkEl('span', 'muted-xs', t('audit.pelicanEmpty')));
        renderAuditChecks('idle');
        if (e && e.name === 'AbortError') {
          diag.className = 'audit-diag is-warn';
          $('auditDiagHead').textContent = t('audit.cancelledTitle');
          $('auditDiagSub').textContent = t('audit.cancelledSub');
          $('auditDiagSub').hidden = false;
        } else {
          diag.className = 'audit-diag is-fail';
          const errDot = mkEl('span', 'status-dot err');
          errDot.setAttribute('aria-hidden', 'true');
          $('auditDiagHead').replaceChildren(errDot, document.createTextNode(t('audit.errTitle')));
          $('auditDiagSub').textContent = e.message || '';
          $('auditDiagSub').hidden = false;
          setStatus(t('status.reqFailed', { msg: e.message }), 'err', true);
        }
      } finally {
        state.auditRunning = false;
        state.auditRunID = '';
        state.auditDone = 0;
        auditAbortCtrl = null;
        $('btnAuditCancel').hidden = true;
        $('btnRunAudit').textContent = t('audit.runBtn');
      }
    });
  });

  // Unified component detail modal (#compDetailDialog: required deps, recommended deps, and main program)
  const compDetailDlg = $('compDetailDialog');
  const setCompDetailNotice = (text, kind = 'ok') => {
    const el = $('compDetailNotice');
    if (!el) return;
    if (!text) {
      el.hidden = true;
      el.textContent = '';
      el.className = 'uninstall-notice';
      return;
    }
    el.textContent = text;
    el.className = 'uninstall-notice ' + (kind === 'err' ? 'err' : kind === 'info' ? 'info' : 'ok');
    el.hidden = false;
  };

  const findActiveCompDetail = () => {
    const sel = state.activeCompDetail;
    if (!sel || !sel.id) return null;
    const tg = currentTargetObj();
    const c = state.summary?.components?.[sel.id] || null;
    const dynamicRemote = c ? c.dynamic_remote !== false : true;
    const buildCompDetail = (role, src, extra = {}) => ({
      role,
      id: src.id,
      name: src.name,
      driver: c?.driver || '',
      supports_versions: Boolean(c && c.role === 'app' && c.driver === 'npm'),
      installed: Boolean(src.installed),
      managed: Boolean(src.managed),
      dynamic_remote: dynamicRemote,
      version: src.version || '',
      latest_version: src.latest_version || c?.latest_version || (!src.installed && sel.latestVersion) || '',
      update_failed: src.installed ? c?.update_failed : sel.failed,
      update_available: Boolean(src.update_available),
      confirmed_latest: Boolean(src.confirmed_latest),
      meets_min: true,
      min_version: '',
      location: src.location || '',
      descLabel: t('comp.aboutLabel'),
      desc: src.name,
      ...extra,
    });

    if (sel.role === 'required') {
      const dep = (tg?.required_deps || []).find((d) => d.id === sel.id);
      if (dep) {
        const desc = dep.id === 'node' && dep.min_version
          ? t('comp.reqNodeDesc', { name: tg?.display_name || '', ver: dep.min_version })
          : dep.min_version
            ? t('comp.reqGenericDesc', { name: tg?.display_name || '', ver: dep.min_version })
            : t('comp.reqGenericDescNoMin', { name: tg?.display_name || '' });
        return buildCompDetail('required', dep, {
          meets_min: Boolean(dep.meets_min),
          min_version: dep.min_version || '',
          descLabel: t('comp.reqLabel'),
          desc,
        });
      }
    }
    if (sel.role === 'recommended') {
      const dep = (tg?.recommended_deps || []).find((d) => d.id === sel.id);
      if (dep) {
        return buildCompDetail('recommended', dep, {
          descLabel: t('comp.reasonLabel'),
          desc: dep.reason || dep.name,
        });
      }
    }
    if (sel.role === 'main' && tg && tg.target_id === sel.id) {
      return buildCompDetail('main', { ...tg, id: tg.target_id, name: tg.display_name }, {
        desc: tg.short_desc || tg.display_name,
      });
    }
    return c ? buildCompDetail(sel.role || 'recommended', c) : null;
  };

  const renderCompDetailDialog = () => {
    const comp = findActiveCompDetail();
    if (!comp) return;
    $('compDetailTitle').textContent = comp.name;

    const curVer = normalizeVer(comp.version);
    const latestVer = normalizeVer(comp.latest_version);
    const confirmedLatest = Boolean(comp.confirmed_latest);

    const belowMin = comp.installed && !comp.meets_min;
    const badge = $('compDetailStatusBadge');
    badge.className = 'badge';
    badge.dataset.variant = 'outline';
    if (!comp.installed) {
      badge.textContent = t('comp.statusMissing');
      badge.classList.add('badge-warn');
    } else if (belowMin) {
      badge.textContent = t('comp.statusBelowMin');
      badge.classList.add('badge-warn');
    } else if (comp.update_available) {
      badge.textContent = t('comp.statusUpdate');
      badge.classList.add('badge-update');
    } else {
      badge.textContent = confirmedLatest ? t('comp.statusInstalled') : t('env.installedBtn');
      badge.classList.add('badge-ok');
    }

    $('compDetailDescLabel').textContent = comp.descLabel || t('comp.aboutLabel');
    $('compDetailDesc').textContent = comp.desc || comp.name;

    const minWarnEl = $('compDetailMinWarn');
    if (comp.installed) {
      const ownerTag = comp.managed ? t('comp.managedTag') : t('comp.externalTag');
      $('compDetailLocal').textContent = curVer ? `${curVer} (${ownerTag})` : ownerTag;
      $('compDetailLocation').textContent = comp.location || '';
      if (belowMin && comp.min_version) {
        minWarnEl.textContent = t('comp.belowMinWarn', { cur: curVer || '?', min: normalizeVer(comp.min_version) });
        minWarnEl.hidden = false;
      } else {
        minWarnEl.hidden = true;
      }
    } else {
      $('compDetailLocal').textContent = t('comp.notInstalledVal');
      $('compDetailLocation').textContent = '';
      minWarnEl.hidden = true;
    }

    $('compDetailTargetVerLabel').textContent = comp.dynamic_remote === false ? t('comp.bundledVerLabel') : t('comp.targetVerLabel');
    const checking = comp.installed ? state.updateRequest : state.activeCompDetail.request;
    $('compDetailTargetVer').textContent = latestVer || t(comp.update_failed ? 'comp.checkFailed' : checking ? 'comp.checkingLatest' : 'comp.latestUnavailable');

    const detail = state.activeCompDetail || {};
    const selVer = detail.selectedVersion || '';
    const selEl = $('selCompHistoryVer');
    if (selEl) {
      const showPicker = Boolean(comp.supports_versions && detail.versionsOpen && Array.isArray(detail.versions));
      selEl.hidden = !showPicker;
      selEl.disabled = state.busy;
      if (showPicker) {
        selEl.textContent = '';
        const blank = document.createElement('option');
        blank.value = '';
        blank.textContent = t('comp.historyPlaceholder');
        selEl.appendChild(blank);
        for (const item of detail.versions) {
          const norm = normalizeVer(item.version);
          const isCur = Boolean(comp.installed && comp.managed && curVer && norm === curVer);
          const opt = document.createElement('option');
          opt.value = item.version;
          opt.disabled = isCur;
          const tags = [];
          if (isCur) tags.push(t('comp.tagCurrent'));
          if (item.is_latest) tags.push(t('comp.tagLatest'));
          opt.textContent = `v${norm || item.version}` + (tags.length ? ` (${tags.join(' · ')})` : '');
          selEl.appendChild(opt);
        }
        selEl.value = selVer;
      }
    }

    const externalNode = comp.id === 'node' && comp.installed && !comp.managed;
    const externalTakeover = comp.installed && !comp.managed && comp.driver === 'npm' &&
      (Boolean(selVer) || comp.update_available || belowMin);
    const externalManual = comp.installed && !comp.managed && comp.driver !== 'msstore' &&
      comp.driver !== 'npm' && (comp.update_available || belowMin);
    if (!state.activeInstallBtn && $('compDetailNotice').hidden && (externalTakeover || externalManual)) {
      const hint = externalTakeover
        ? t(selVer ? 'comp.externalVersionTakeoverHint' : 'comp.externalTakeoverHint')
        : externalNode
          ? t('comp.externalNodeHint')
          : t('comp.externalManualHint', { name: comp.name });
      setCompDetailNotice(hint, 'info');
    }

    const actBtn = $('btnCompDetailAction');
    actBtn.className = 'btn';
    delete actBtn.dataset.variant;
    if (selVer) {
      const verLabel = `v${normalizeVer(selVer) || selVer}`;
      actBtn.textContent = t(externalTakeover ? 'comp.installAndSwitchVersionBtn' : 'comp.installVersionBtn', { ver: verLabel });
      actBtn.disabled = state.busy;
    } else if (!comp.installed) {
      actBtn.textContent = t('env.install');
      actBtn.disabled = state.busy;
    } else if (belowMin || comp.update_available) {
      actBtn.textContent = t(externalManual ? 'comp.manualUpdate' : externalTakeover ? 'comp.installAndSwitch' : 'env.update');
      actBtn.dataset.variant = 'outline';
      actBtn.classList.add(belowMin ? 'btn-warn-accent' : 'btn-update-accent');
      actBtn.disabled = state.busy || externalManual;
    } else {
      actBtn.textContent = confirmedLatest ? t('comp.statusInstalled') : t('env.installedBtn');
      actBtn.dataset.variant = 'outline';
      actBtn.classList.add('btn-installed');
      actBtn.disabled = true;
    }
    const histBtn = $('btnCompDetailVersions');
    if (histBtn) {
      histBtn.hidden = !comp.supports_versions;
      histBtn.disabled = state.busy || Boolean(detail.verRequest);
      histBtn.textContent = detail.verRequest ? t('comp.historyLoading') : t('comp.historyBtn');
    }
    $('btnCloseCompDetail').disabled = state.busy;
  };

  const openCompDetailDialog = async (role, id) => {
    if (state.busy || !id) return;
    const component = state.summary.components[id];
    const detail = { role, id };
    if (component?.dynamic_remote && !component.installed) detail.request = new AbortController();
    state.activeCompDetail = detail;
    setCompDetailNotice('');
    renderCompDetailDialog();
    compDetailDlg.showModal();
    if (!detail.request) return;
    const { signal } = detail.request;
    try {
      const data = await apiGet(`/api/inspect?updates_only=1&component_id=${encodeURIComponent(id)}`, signal);
      if (data.ok && data.inventory_id === state.inventoryID) detail.latestVersion = data.updates[id]?.latest_version;
    } catch (_) {
    } finally {
      detail.request = null;
      detail.failed = !detail.latestVersion;
      if (!signal.aborted && state.activeCompDetail === detail && compDetailDlg.open) renderCompDetailDialog();
    }
  };

  compDetailDlg.addEventListener('close', () => {
    state.activeCompDetail?.request?.abort();
    state.activeCompDetail?.verRequest?.abort();
  });
  $('btnCloseCompDetail').addEventListener('click', () => {
    if (state.busy) return;
    compDetailDlg.close();
  });
  compDetailDlg.addEventListener('cancel', (e) => {
    if (state.busy) e.preventDefault();
  });

  $('btnCompDetailVersions').addEventListener('click', async () => {
    const comp = findActiveCompDetail();
    const detail = state.activeCompDetail;
    if (!comp || !comp.supports_versions || !detail || state.busy || detail.verRequest) return;
    if (detail.versionsOpen) {
      detail.versionsOpen = false;
      detail.selectedVersion = '';
      setCompDetailNotice('');
      renderCompDetailDialog();
      return;
    }
    if (Array.isArray(detail.versions)) {
      detail.versionsOpen = true;
      renderCompDetailDialog();
      $('selCompHistoryVer')?.focus();
      return;
    }
    const req = new AbortController();
    detail.verRequest = req;
    setCompDetailNotice('');
    renderCompDetailDialog();
    try {
      const data = await apiGet(`/api/versions?component_id=${encodeURIComponent(comp.id)}`, req.signal);
      if (state.activeCompDetail !== detail || req.signal.aborted) return;
      detail.verRequest = null;
      if (data.ok && Array.isArray(data.versions)) {
        detail.versions = data.versions;
        detail.versionsOpen = true;
      } else {
        setCompDetailNotice(data.error || t('comp.historyLoadFailed', { err: '' }), 'err');
      }
      renderCompDetailDialog();
      if (detail.versionsOpen) $('selCompHistoryVer')?.focus();
    } catch (e) {
      if (state.activeCompDetail !== detail || req.signal.aborted) return;
      detail.verRequest = null;
      setCompDetailNotice(t('comp.historyLoadFailed', { err: e.message || String(e) }), 'err');
      renderCompDetailDialog();
    }
  });

  $('selCompHistoryVer').addEventListener('change', (e) => {
    const detail = state.activeCompDetail;
    if (!detail || state.busy) return;
    detail.selectedVersion = String(e.target.value || '').trim();
    setCompDetailNotice('');
    renderCompDetailDialog();
  });

  $('btnCompDetailAction').addEventListener('click', async () => {
    const comp = findActiveCompDetail();
    const detail = state.activeCompDetail;
    if (!comp || state.busy) return;
    const selVer = detail?.selectedVersion || '';
    const belowMin = comp.installed && !comp.meets_min;
    if (!selVer && comp.installed && !belowMin && !comp.update_available) return;
    setCompDetailNotice('');
    const isUpdate = !selVer && comp.installed;
    const labelKey = isUpdate ? 'status.updating' : 'status.installing';
    const externalManual = !selVer && comp.installed && !comp.managed && comp.driver !== 'msstore' &&
      comp.driver !== 'npm' && (comp.update_available || belowMin);
    if (externalManual) return;
    const allowTakeover = comp.installed && !comp.managed && comp.driver === 'npm' &&
      (Boolean(selVer) || comp.update_available || belowMin);
    const opLabel = selVer ? `${comp.name} v${normalizeVer(selVer) || selVer}` : comp.name;
    await runComponentOp(t(labelKey, { name: opLabel }), async () => {
      state.activeInstallBtn = 'comp';
      setBtnLoading($('btnCompDetailAction'), t(isUpdate ? 'env.updating' : 'env.downloading'));
      try {
        const payload = {
          component_id: comp.id,
          inventory_id: state.inventoryID,
          allow_takeover: allowTakeover,
        };
        if (selVer) payload.version = selVer;
        const res = await apiPost('/api/install', payload);
        state.activeInstallBtn = '';
        if (res.ok) {
          if (detail) {
            detail.selectedVersion = '';
            detail.versionsOpen = false;
          }
          const sep = locale === 'en' ? '; ' : '；';
          const colon = locale === 'en' ? ': ' : '：';
          const msgDetail = (res.results || []).map((r) => `${r.display_name}${colon}${r.detail}`).join(sep);
          const msg = msgDetail || t('status.opDone', { name: opLabel });
          setStatus(msg, 'ok', false);
          setCompDetailNotice('✓ ' + msg, 'ok');
        } else {
          const errMsg = res.error || t('status.installFailed', { name: opLabel });
          setStatus(errMsg, 'err', true);
          setCompDetailNotice(errMsg, 'err');
        }
      } catch (e) {
        state.activeInstallBtn = '';
        const errMsg = t('status.reqFailed', { msg: e.message });
        setStatus(errMsg, 'err', true);
        setCompDetailNotice(errMsg, 'err');
      } finally {
        state.activeInstallBtn = '';
      }
    });
  });

  // Card 1: One-click queue modal (RequiredDeps + Main Target only, strictly excluding RecommendedDeps)
  const envQueueDlg = $('envQueueDialog');
  $('btnCloseEnvQueue').addEventListener('click', () => { if (!state.busy) envQueueDlg.close(); });
  $('btnEnvQueueDone').addEventListener('click', () => { if (!state.busy) envQueueDlg.close(); });
  envQueueDlg.addEventListener('cancel', (e) => { if (state.busy) e.preventDefault(); });

  const renderEnvQueue = (queue) => {
    const box = $('envQueueList');
    box.innerHTML = '';
    for (const item of queue) {
      const row = document.createElement('div');
      row.className = 'queue-row';
      const name = document.createElement('span');
      name.textContent = item.name;
      const st = document.createElement('span');
      st.className = 'queue-st' + (item.status === 'done' ? ' ok' : item.status === 'error' ? ' err' : '');
      if (item.status === 'running') {
        const sp = document.createElement('span');
        sp.className = 'ao-spinner sm';
        sp.setAttribute('aria-hidden', 'true');
        st.append(sp, document.createTextNode(t(item.isUpdate ? 'queue.updating' : 'queue.running')));
      } else if (item.status === 'done') {
        st.textContent = t('queue.done');
      } else if (item.status === 'error') {
        st.textContent = t('queue.failed');
      } else if (item.status === 'unknown') {
        st.textContent = t('queue.unknown');
      } else {
        st.textContent = t('queue.pending');
      }
      row.append(name, st);
      box.appendChild(row);
    }
  };

  $('btnEnvAction').addEventListener('click', async () => {
    const tg = currentTargetObj();
    if (!tg || state.busy) return;
    const queue = envItems(tg).filter((item) => item.selected);
    if (!queue.length) return;
    const isUpdate = queue.every((item) => item.isUpdate);
    const names = queue.map((item) => item.name).join(', ');
    const request = { target_id: tg.target_id, component_ids: queue.map((item) => item.id), inventory_id: state.inventoryID };
    $('envQueueTitle').textContent = $('btnEnvAction').textContent;
    const liveEl = $('envQueueLive');
    liveEl.hidden = true;
    liveEl.textContent = '';
    queue[0].status = 'running';
    renderEnvQueue(queue);
    envQueueDlg.showModal();
    await runComponentOp(t(isUpdate ? 'status.updating' : 'status.installing', { name: names }), async () => {
      setBtnLoading($('btnEnvAction'), t(isUpdate ? 'env.updating' : 'env.downloading'));
      state.activeInstallBtn = 'queue';
      try {
        const res = await apiPost('/api/install', request);
        for (const item of queue) {
          const result = res.results?.find((entry) => entry.id === item.id);
          item.status = result ? (result.success ? 'done' : 'error') : 'unknown';
        }
        renderEnvQueue(queue);
        if (res.ok) {
          const okMsg = t('status.opDone', { name: names });
          liveEl.textContent = '✓ ' + okMsg;
          liveEl.className = 'uninstall-notice ok';
          liveEl.hidden = false;
          setStatus(okMsg, 'ok', false);
        } else {
          const errMsg = res.error || t('status.installFailed', { name: names });
          liveEl.textContent = errMsg;
          liveEl.className = 'uninstall-notice err';
          liveEl.hidden = false;
          setStatus(errMsg, 'err', true);
        }
      } catch (e) {
        for (const item of queue) item.status = 'unknown';
        renderEnvQueue(queue);
        const errMsg = t('status.reqFailed', { msg: e.message });
        liveEl.textContent = errMsg;
        liveEl.className = 'uninstall-notice err';
        liveEl.hidden = false;
        setStatus(errMsg, 'err', true);
      } finally {
        state.activeInstallBtn = '';
      }
    });
  });

  // Card 2 [⚡ Test]: Pure in-memory two-phase diagnosis + structured dialog (NEVER writes config)
  $('btnTestConn').addEventListener('click', async () => {
    const tg = currentTargetObj();
    if (!tg || state.busy) return;
    const form = readConfigForm(tg);
    if (!form.base_url && !tg.key_configured && !tg.saved_profile?.has_key) {
      setStatus(t('status.fillBaseURL'), 'err', false);
      $('inpBaseURL').focus();
      return;
    }
    if (!tg.key_configured && !tg.saved_profile?.has_key && !form.api_key) {
      setStatus(t('status.fillTestKey'), 'err', false);
      $('inpAPIKey').focus();
      return;
    }
    await runLocalOp(t('status.testingConn', { name: groupLabel(tg) }), async () => {
      state.diagTesting = true;
      showDiagLoading();
      try {
        const testPayload = {
          target_id: form.target_id,
          base_url: form.base_url,
          api_key: form.api_key,
          model: form.model,
        };
        if (form.auth_mode) testPayload.auth_mode = form.auth_mode;
        const res = await apiPost('/api/test', testPayload);
        state.diagTesting = false;
        $('btnCloseDiag').disabled = false;
        if (res.ok) {
          if (res.url_corrected && res.base_url) {
            if (sameBaseURL(state.loadedBaseURL, form.base_url)) {
              state.loadedBaseURL = res.base_url;
            }
            $('inpBaseURL').value = res.base_url;
            state.dirty = true;
          }
          if (tg.supports_auth_mode && (res.auth_mode === 'bearer' || res.auth_mode === 'x_api_key')) {
            if ($('selAuthMode').value !== res.auth_mode) {
              $('selAuthMode').value = res.auth_mode;
              state.dirty = true;
              updateAdvButton(tg);
            }
          }
          if (res.chat_ok) {
            const replyText = res.reply_text || res.reply || '';
            const reply = replyText ? t('status.replySuffix', { text: replyText }) : '';
            const model = res.tested_model || res.model || '';
            setStatus(model
              ? t('status.connPass', { model, ms: res.latency_ms, reply })
              : t('status.connPassNoModel', { ms: res.latency_ms, reply }), 'ok', false);
            showDiagDialog(res);
          } else if (res.gateway_ok === false) {
            const errTitle = res.chat_status_code > 0
              ? `${t('status.connFailed')} (HTTP ${res.chat_status_code})`
              : t('status.connFailed');
            setStatus(res.chat_error || errTitle, 'err', false);
            showDiagErrorDialog({
              title: errTitle,
              cause: res.chat_error || res.error || '',
              error: res.chat_error || res.error || '',
            }, res.base_url || form.base_url);
          } else {
            const codeHint = res.chat_status_code > 0 ? `HTTP ${res.chat_status_code}` : t('status.chatFailedShort');
            setStatus(t('status.gatewayOkChatFail', { hint: codeHint, quota: res.quota_likely ? t('status.quotaHint') : '' }), 'warn', false);
            showDiagDialog(res);
          }
        } else {
          setStatus(res.title || res.error || t('status.connFailed'), 'err', false);
          showDiagErrorDialog(res, form.base_url);
        }
      } catch (e) {
        state.diagTesting = false;
        $('btnCloseDiag').disabled = false;
        setStatus(t('status.reqFailed', { msg: e.message }), 'err', true);
        showDiagErrorDialog({ title: t('status.connFailed'), error: e.message }, form.base_url);
      } finally {
        state.diagTesting = false;
        $('btnCloseDiag').disabled = false;
      }
    });
  });

  // Card 2 [Save Config]: Pure offline verbatim atomic write (zero HTTP)
  const saveConfigAction = async ({ presetExplicit = false } = {}) => {
    const tg = currentTargetObj();
    if (!tg || state.busy) return false;
    clearSaveFeedback(true);
    const form = readConfigForm(tg, { presetExplicit });
    if (!form.base_url && !tg.key_configured && !tg.saved_profile?.has_key) {
      setStatus(t('status.fillBaseURL'), 'err', false);
      $('inpBaseURL').focus();
      return false;
    }
    if (!tg.key_configured && !tg.saved_profile?.has_key && !form.api_key) {
      setStatus(t('status.fillKey'), 'err', false);
      $('inpAPIKey').focus();
      return false;
    }
    const lbl = groupLabel(tg);
    let saved = false;
    await act(t('status.savingCfg', { name: lbl }), async () => {
      const res = await apiPost('/api/configure', form);
      if (res.ok) {
        saved = true;
        state.dirty = false;
        state.slotsTouched = false;
        resetKeyVisibility(true);
        delete state.presetDraftByTarget[tg.target_id];
        await refresh(false);
        applyActionSuccess(t('status.savedOk', { name: lbl }), res.warnings);
      } else {
        setStatus(res.title || res.error || t('status.saveFailed'), 'err', true);
      }
    });
    if (saved) flashSaveFeedback();
    return saved;
  };
  $('btnSaveCfg').addEventListener('click', () => saveConfigAction());

  // CLI custom workspace folder picker & reset
  $('btnPickWorkspace').addEventListener('click', async () => {
    if (state.busy) return;
    const curDir = state.summary?.workspace_dir || '';
    await act(t('ws.picking'), async () => {
      const res = await apiPost('/api/workspace/dir', { pick: true, initial_dir: curDir });
      if (res.ok && res.cancelled) return;
      if (res.ok) {
        await refresh(false);
        setStatus(t('ws.updated', { dir: res.workspace_dir || '' }), 'ok', false);
      } else {
        setStatus(res.title || res.error || t('ws.pickFailed'), 'err', false);
      }
    }, false);
  });

  $('btnResetWorkspace').addEventListener('click', async () => {
    if (state.busy || !state.summary?.custom_workspace) return;
    await act(t('ws.picking'), async () => {
      const res = await apiPost('/api/workspace/dir', { reset: true });
      if (res.ok) {
        await refresh(false);
        setStatus(t('ws.resetOk', { dir: res.workspace_dir || '' }), 'ok', false);
      } else {
        setStatus(res.title || res.error || t('ws.pickFailed'), 'err', false);
      }
    }, false);
  });

  // Bottom Primary CTA: Pure process launcher (checks only binary + required deps)
  $('btnLaunchClient').addEventListener('click', async () => {
    const tg = currentTargetObj();
    if (!tg || state.busy || $('btnLaunchClient').disabled) return;
    await act(t('status.launching', { name: tg.display_name }), async () => {
      const res = await apiPost('/api/workspace', { target_id: tg.target_id });
      if (res.ok) {
        setStatus(t('status.launched', { name: tg.display_name }), 'ok', false);
      } else {
        setStatus(res.title || res.error || t('status.launchFailed'), 'err', true);
      }
    });
  });

  // Maintenance actions
  const requestSelfUpdate = async (download) => {
    if (state.busy) return;
    const label = download ? t('status.downloadingUpdate', { ver: state.updateVersion }) : t('status.checkingUpdate');
    await act(label, async () => {
      const res = await apiPost('/api/update', download ? { download: true } : {});
      if (!res.ok) {
        setStatus(res.title || res.error || t('status.updateFailed'), 'err', true);
        return;
      }
      if (res.self_update_manual) {
        setStatus(t('status.updateManualMsg', { ver: res.self_update_manual }), 'warn', false);
        return;
      }
      const ver = res.self_update_ready || res.self_update_available;
      setSelfUpdate(ver, Boolean(res.self_update_ready));
      if (res.self_update_skipped) setStatus(t('status.updateSkippedDev'), 'warn', false);
      else if (!ver) setStatus(t('status.updateSynced'), 'ok', false);
      else setStatus(t(state.updateReady ? 'status.updateReadyMsg' : 'status.updateAvailableMsg', { ver }), 'ok', false);
    });
  };
  $('btnCheckUpdate').addEventListener('click', () => requestSelfUpdate(false));

  const dlg = $('uninstallDialog');
  const confirmDlg = $('uninstallConfirmDialog');
  let pendingUninstallItem = null;

  const renderUninstallDialog = () => {
    const body = $('uninstallBody');
    if (!body) return;
    body.innerHTML = '';
    const items = state.summary?.installed_env || [];
    const clients = items.filter((it) => it.category === 'client');
    const deps = items.filter((it) => it.category === 'dependency');

    const appendGroup = (title, list) => {
      if (!list.length) return;
      const group = document.createElement('div');
      group.className = 'uninstall-group';
      const head = document.createElement('div');
      head.className = 'uninstall-group-title';
      head.textContent = title;
      group.appendChild(head);

      for (const it of list) {
        const row = document.createElement('div');
        row.className = 'uninstall-row';

        const meta = document.createElement('div');
        meta.className = 'uninstall-meta';
        const nameLine = document.createElement('div');
        nameLine.className = 'uninstall-name-line';
        const nameSpan = document.createElement('span');
        nameSpan.textContent = it.name;
        nameLine.appendChild(nameSpan);
        if (it.version) {
          const verSpan = document.createElement('span');
          verSpan.className = 'uninstall-ver';
          verSpan.textContent = it.version;
          nameLine.appendChild(verSpan);
        }
        if (it.category === 'dependency' && it.tier) {
          const tierSpan = document.createElement('span');
          tierSpan.className = 'tier-tag';
          tierSpan.textContent = it.tier === 'required' ? t('uninstall.tierRequired') : t('uninstall.tierRecommended');
          nameLine.appendChild(tierSpan);
        }
        meta.appendChild(nameLine);
        if (it.sub_note) {
          const reason = document.createElement('div');
          reason.className = 'muted-xs';
          reason.textContent = it.sub_note;
          meta.appendChild(reason);
        }

        const btn = document.createElement('button');
        btn.type = 'button';
        btn.className = 'btn';
        btn.dataset.variant = 'outline';
        btn.dataset.size = 'xs';
        btn.textContent = t('uninstall.oneBtn');
        btn.disabled = state.busy || Boolean(it.disabled);
        if (it.sub_note) btn.title = it.sub_note;
        btn.addEventListener('click', () => openUninstallConfirm(it));

        row.append(meta, btn);
        group.appendChild(row);
      }
      body.appendChild(group);
    };

    if (!clients.length && !deps.length) {
      const empty = document.createElement('div');
      empty.className = 'uninstall-empty';
      empty.textContent = t('uninstall.empty');
      body.appendChild(empty);
    } else {
      appendGroup(t('uninstall.groupClients'), clients);
      appendGroup(t('uninstall.groupDeps'), deps);
    }

    appendGroup(t('uninstall.groupSelf'), [{
      id: 'self',
      category: 'self',
      name: 'agent-onboard',
      version: state.summary?.version || '',
      managed: true,
    }]);

    $('btnCancelUninstall').disabled = state.busy;
  };

  const setUninstallNotice = (text, kind = 'ok') => {
    const el = $('uninstallNotice');
    if (!el) return;
    if (!text) {
      el.hidden = true;
      el.textContent = '';
      el.className = 'uninstall-notice';
      return;
    }
    el.textContent = text;
    el.className = 'uninstall-notice ' + (kind === 'err' ? 'err' : 'ok');
    el.hidden = false;
  };

  const openUninstallConfirm = (item) => {
    if (!item || state.busy || item.disabled) return;
    pendingUninstallItem = item;
    $('uninstallConfirmTitle').textContent = t('uninstall.confirmTitle', { name: item.name });
    const ownerTag = item.id === 'self' ? '' : (item.managed ? t('comp.managedTag') : t('comp.externalTag'));
    const parts = [item.name, item.version].filter(Boolean);
    $('uninstallConfirmMeta').textContent = ownerTag ? `${parts.join(' ')} (${ownerTag})` : parts.join(' ');
    const locEl = $('uninstallConfirmLocation');
    locEl.textContent = item.location || '';
    locEl.hidden = !item.location;

    const warns = [];
    if (Array.isArray(item.used_by) && item.used_by.length > 0) {
      warns.push(t('uninstall.warnUsedBy', { users: item.used_by.join(' / ') }));
    }
    if (item.id === 'wt') {
      warns.push(t('uninstall.warnWT'));
    }
    if (item.requires_admin) {
      warns.push(t('uninstall.warnAdmin'));
    }
    if (item.id === 'self') {
      warns.push(t('uninstall.warnSelf'));
    }
    const warnEl = $('uninstallConfirmWarn');
    warnEl.textContent = warns.join('\n');
    warnEl.hidden = warns.length === 0;
    confirmDlg.showModal();
  };

  const closeUninstallConfirm = () => {
    if (state.busy) return;
    pendingUninstallItem = null;
    if (confirmDlg.open) confirmDlg.close();
  };

  $('btnOpenUninstall').addEventListener('click', () => {
    if (state.busy) return;
    setUninstallNotice('');
    renderUninstallDialog();
    dlg.showModal();
  });
  $('btnCancelUninstall').addEventListener('click', () => {
    if (state.busy) return;
    dlg.close();
  });
  dlg.addEventListener('cancel', (e) => {
    if (state.busy) e.preventDefault();
  });
  $('btnCloseUninstallConfirm').addEventListener('click', closeUninstallConfirm);
  $('btnUninstallConfirmCancel').addEventListener('click', closeUninstallConfirm);
  confirmDlg.addEventListener('cancel', (e) => {
    if (state.busy) {
      e.preventDefault();
      return;
    }
    pendingUninstallItem = null;
  });
  $('btnUninstallConfirmOk').addEventListener('click', () => {
    const item = pendingUninstallItem;
    if (!item || state.busy) return;
    pendingUninstallItem = null;
    if (confirmDlg.open) confirmDlg.close();
    runUninstallTarget(item);
  });

  const runUninstallTarget = async (item) => {
    if (!item || state.busy) return;
    setUninstallNotice('');
    await runComponentOp(t('status.uninstallingOne', { name: item.name }), async () => {
      try {
        const payload = item.id === 'self'
          ? { target_id: item.id }
          : { target_id: item.id, inventory_id: state.inventoryID };
        const res = await apiPost('/api/uninstall', payload);
        if (res.ok && res.self_exit) {
          exiting = true;
          const finalMsg = t('status.uninstalledSelfExit');
          setUninstallNotice('✓ ' + finalMsg, 'ok');
          setStatus(finalMsg, 'ok', false);
          setTimeout(() => { if (isNative) postNative('close'); else window.close(); }, 400);
          return;
        }
        if (res.ok) {
          setStatus(t('status.uninstalledOne', { name: item.name }), 'ok', false);
          setUninstallNotice('✓ ' + t('status.uninstalledOne', { name: item.name }), 'ok');
        } else {
          const errMsg = res.title || res.error || t('status.uninstallOneFailed', { name: item.name });
          setUninstallNotice(errMsg, 'err');
        }
      } catch (e) {
        const errMsg = t('status.reqFailed', { msg: e.message });
        setUninstallNotice(errMsg, 'err');
      }
    });
  };

  $('btnRestartUpdate').addEventListener('click', async () => {
    if (state.busy || state.restarting || !state.updateVersion) return;
    if (!state.updateReady) return requestSelfUpdate(true);
    state.restarting = true;
    setBusy(true, t('status.restartingTo', { ver: state.updateVersion }));
    try {
      const res = await apiPost('/api/update/restart', {});
      if (!res.ok) {
        state.restarting = false;
        setStatus(res.title || res.error || t('status.restartFailed'), 'err', true);
        setBusy(false);
      }
    } catch (e) {
      state.restarting = false;
      setStatus(t('status.restartReqFailed', { msg: e.message }), 'err', true);
      setBusy(false);
    }
  });

  let sseRetryMs = 1000;
  let sseReconnectTimer = null;
  const connectSSE = () => {
    if (exiting) return;
    const es = new EventSource('/api/events');
    es.onopen = () => { sseRetryMs = 1000; };
    es.onerror = () => {
      es.close();
      if (exiting || sseReconnectTimer) return;
      const delay = sseRetryMs;
      sseRetryMs = Math.min(sseRetryMs * 2, 10000);
      sseReconnectTimer = setTimeout(() => {
        sseReconnectTimer = null;
        connectSSE();
      }, delay);
    };
    es.addEventListener('log', (e) => {
      try { appendLog(JSON.parse(e.data)); } catch (_) { appendLog(e.data); }
    });
    es.addEventListener('status', (e) => {
      try {
        const st = JSON.parse(e.data);
        if (typeof st.busy === 'boolean' && st.busy !== state.busy) {
          if (!st.busy && localOp) return;
          setBusy(st.busy);
        }
      } catch (_) {}
    });
    es.addEventListener('self_update', (e) => {
      try {
        const update = JSON.parse(e.data);
        setSelfUpdate(update.version, update.ready);
      } catch (_) {}
    });
    es.addEventListener('audit_progress', (e) => {
      try {
        renderAuditProgress(JSON.parse(e.data));
      } catch (_) {}
    });
  };

  if (!isNative) {
    setInterval(() => { if (!exiting) apiPost('/api/heartbeat', {}).catch(() => {}); }, 3000);
  }

  window.addEventListener('focus', async () => {
    if (!state.booted || state.busy || exiting) return;
    if (state.view !== 'main' && state.view !== 'maint') return;
    if ($('diagDialog').open || $('auditDialog').open || $('compDetailDialog').open || $('uninstallDialog').open || $('uninstallConfirmDialog').open || $('envQueueDialog').open || $('advConfigDialog').open) return;
    let proxyChanged = false;
    if (Date.now() - state.lastInspectAt >= 5000) {
      const prevSig = state.lastProxySig;
      const ok = await refresh(false);
      if (ok && prevSig && state.lastProxySig && state.lastProxySig !== prevSig) {
        proxyChanged = true;
      }
    }
    if (proxyChanged) {
      void refreshNetCheck(true);
    } else if (!state.netChecking && (Date.now() - state.lastNetCheckAt >= 15000)) {
      void refreshNetCheck(false);
    }
  });

  const boot = async () => {
    $('bootSpinner').hidden = false;
    $('bootText').textContent = t('boot.loading');
    $('btnBootRetry').hidden = true;
    const ok = await refresh(false);
    if (ok) {
      state.booted = true;
      $('btnOpenSettings').disabled = false;
      $('bootOverlay').hidden = true;
      document.body.dataset.view = state.view;
      $('mainView').hidden = state.view !== 'main';
      setStatus('', 'ok', false);
      if (!state.busy && !exiting) {
        refreshUpdatesOnly();
        void refreshNetCheck(true);
      }
    } else {
      $('bootSpinner').hidden = true;
      $('bootText').textContent = t('boot.failed');
      $('btnBootRetry').hidden = false;
    }
  };
  $('btnBootRetry').addEventListener('click', boot);
  connectSSE();
  boot();
})();
