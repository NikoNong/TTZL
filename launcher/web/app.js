/* TTZL desktop launcher. All game and runtime facts come from the local service. */
'use strict';

(() => {
  const $ = (id) => document.getElementById(id);
  const apiToken = typeof window.TTZL_TOKEN === 'string' ? window.TTZL_TOKEN : '';
  const labels = { ttzl: 'TTZL 原版', crownless: 'Crownless' };
  const pageNames = { library: '游戏大厅', saves: '存档管理', history: '运行日志' };
  let status = null;
  let connected = false;
  let pending = '';
  let currentPage = 'library';
  let lastEventSignature = '';
  let polling = false;
  let toastTimer;
  let games = [];
  let shuttingDown = false;
  let lastFailure = '';
  let savesStatus = null;
  let savesAvailable = false;
  let savesLoading = false;
  let saveSelectedProfile = '';
  let saveImportTarget = '';
  let saveImportMode = '';
  let savePreview = null;
  let saveTransferMode = 'export';
  let saveTransferTarget = '';
  let saveRestoreBackupId = '';
  const originalCatalogs = new Set(['ttzl-2.9.6', 'purgatory-11.18.1']);
  const saveImportModes = {
    original: { target: 'ttzl', title: '导入原版存档', sourceLabel: '原版存档 ZIP', sourceName: '原版' },
    'to-original': { target: 'ttzl', title: '从 Crownless 导回（只同步进度）', sourceLabel: 'Crownless 进度 ZIP', sourceName: 'Crownless' },
    'from-original': { target: 'crownless', title: '从原版导入', sourceLabel: '原版存档 ZIP', sourceName: '原版' },
    crownless: { target: 'crownless', title: '导入 Crownless 存档', sourceLabel: 'Crownless 存档 ZIP', sourceName: 'Crownless' },
  };

  function setText(id, value) {
    const element = $(id);
    const next = value == null || value === '' ? '—' : String(value);
    if (element && element.textContent !== next) element.textContent = next;
  }

  function makeIcon(name, extraClass = '') {
    const icon = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
    icon.setAttribute('class', `icon ${extraClass}`.trim());
    icon.setAttribute('aria-hidden', 'true');
    const use = document.createElementNS('http://www.w3.org/2000/svg', 'use');
    use.setAttribute('href', `#i-${name}`);
    icon.append(use);
    return icon;
  }

  function profile() {
    return (status?.profiles || []).find((item) => item.id === status?.activeProfile) || null;
  }

  function profileName() {
    const selected = profile();
    return selected?.label || labels[status?.activeProfile] || 'TTZL 原版';
  }

  function byteSize(value) {
    const bytes = Number(value);
    if (!Number.isFinite(bytes) || bytes <= 0) return '—';
    if (bytes < 1024 * 1024) return `${(bytes / 1024).toFixed(0)} KB`;
    if (bytes < 1024 * 1024 * 1024) return `${(bytes / 1024 / 1024).toFixed(1)} MB`;
    return `${(bytes / 1024 / 1024 / 1024).toFixed(2)} GB`;
  }

  function fileName(path) {
    return String(path || '').split(/[\\/]/).pop() || '游戏包';
  }

  function versionLabel(info) {
    if (!info) return '未导入';
    return info.versionName ? `v${info.versionName}` : (info.versionCode ? `版本 ${info.versionCode}` : '版本未知');
  }

  function bundledReady() {
    return status?.runtimeMode === 'bundled' && status?.bundledRuntime?.ready === true;
  }

  function runState() {
    if (shuttingDown) return { title: '启动器已退出', badge: '已退出', description: '可以关闭此窗口。' };
    if (!connected) return { title: status ? '连接已断开' : '正在连接…', badge: '未连接', description: status ? '正在重新连接。' : '' };
    if (status.runActive) return { title: '游戏运行中', badge: '运行中', description: status.message || '日志自动保存。', good: true };
    if (status.busy || pending === 'start') return { title: pending === 'import' ? '正在读取游戏…' : '正在准备…', badge: '处理中', description: status.message || '请稍候。' };
    if (!profile()?.game) return { title: '请先导入游戏', badge: '未导入', description: '选择作者发布的 APK 或 APKS。' };
    if (!bundledReady()) return { title: '运行文件不完整，请重新解压', badge: '文件不完整', description: '' };
    return { title: '准备就绪', badge: '就绪', description: '点击「开始游戏」即可运行。', good: true };
  }

  function mutationsLocked() {
    return !connected || Boolean(pending || status?.busy || status?.runActive);
  }

  function showPage(page, updateHash = true) {
    if (!pageNames[page]) page = 'library';
    currentPage = page;
    for (const [key, name] of Object.entries(pageNames)) {
      const section = $(`page-${key}`);
      section.hidden = key !== page;
      section.classList.toggle('active', key === page);
      const button = document.querySelector(`[data-page="${key}"]`);
      button.classList.toggle('active', key === page);
      if (key === page) button.setAttribute('aria-current', 'page');
      else button.removeAttribute('aria-current');
      if (key === page) setText('breadcrumbPage', name);
    }
    if (updateHash) history.replaceState(null, '', `#${page}`);
    window.scrollTo(0, 0);
    if (page === 'saves') refreshSaveStatus();
  }

  function showToast(message, isError = false, duration = 6500) {
    clearTimeout(toastTimer);
    const toast = document.createElement('div');
    toast.className = `toast${isError ? ' error' : ''}`;
    toast.setAttribute('role', isError ? 'alert' : 'status');
    toast.append(makeIcon(isError ? 'info' : 'check'));
    const text = document.createElement('span');
    text.textContent = String(message);
    toast.append(text);
    const close = document.createElement('button');
    close.className = 'icon-button';
    close.setAttribute('aria-label', '关闭提示');
    close.append(makeIcon('close'));
    close.addEventListener('click', () => toast.remove());
    toast.append(close);
    $('toastRegion').replaceChildren(toast);
    if (duration > 0) toastTimer = setTimeout(() => toast.remove(), duration);
  }

  async function api(path, body, blob = false) {
    const options = {
      method: body === undefined ? 'GET' : 'POST',
      headers: { 'X-TTZL-Token': apiToken },
      cache: 'no-store',
      credentials: 'same-origin',
    };
    if (body !== undefined) {
      options.headers['Content-Type'] = 'application/json';
      options.body = JSON.stringify(body);
    }
    let response;
    try {
      response = await fetch(`/api/${path}`, options);
    } catch (_) {
      throw new Error('连接已断开，请重新打开启动器。');
    }
    if (!response.ok) {
      let detail = `操作未完成（${response.status}）`;
      try {
        const data = await response.json();
        if (typeof data.error === 'string') detail = data.error;
      } catch (_) { /* An unavailable service may return a non-JSON response. */ }
      throw new Error(detail);
    }
    if (blob) {
      let warning = response.headers.get('X-TTZL-Export-Warning') || '';
      try { warning = decodeURIComponent(warning.replace(/\+/g, ' ')); } catch (_) { /* Keep the received warning. */ }
      return { blob: await response.blob(), disposition: response.headers.get('Content-Disposition') || '', warning };
    }
    if (response.status === 204) return {};
    return response.json();
  }

  async function refreshStatus() {
    if (polling || shuttingDown) return;
    polling = true;
    try {
      const next = await api('status');
      if (!next || !Array.isArray(next.profiles)) throw new Error('状态信息不完整');
      status = next;
      connected = true;
      $('connectionBanner').hidden = true;
      render();
      notifyAsyncFailure(next);
    } catch (_) {
      connected = false;
      $('connectionBanner').hidden = false;
      setText('connectionTitle', '连接已断开');
      setText('connectionSubtitle', '正在自动重试');
      $('connectionDot').className = 'status-dot offline';
      setText('launchHint', '请保持启动器运行');
      renderLocks();
    } finally {
      polling = false;
    }
  }

  function notifyAsyncFailure(next) {
    const latest = next?.events?.[next.events.length - 1];
    if (!next?.busy && latest && /^未完成[：:]/.test(latest.message || '')) {
      const identity = `${latest.time}|${latest.message}`;
      if (identity !== lastFailure) {
        lastFailure = identity;
        showToast(latest.message, true, 0);
      }
    }
  }

  async function runAsyncOperation(endpoint, body) {
    await api(endpoint, body);
    // An accepted request is not evidence that importing succeeded.
    // Keep the action pending until the service reports the actual result.
    while (!shuttingDown) {
      const next = await api('status');
      status = next;
      connected = true;
      render();
      if (!next.busy) {
        // The service appends the failure event just after clearing its busy flag.
        await new Promise((resolve) => setTimeout(resolve, 120));
        const settled = await api('status');
        status = settled;
        render();
        const latest = settled.events?.[settled.events.length - 1];
        if (latest && /^未完成[：:]/.test(latest.message || '')) {
          lastFailure = `${latest.time}|${latest.message}`;
          throw new Error(String(latest.message).replace(/^未完成[：:]\s*/, ''));
        }
        return settled;
      }
      await new Promise((resolve) => setTimeout(resolve, 650));
    }
    throw new Error('启动器已经退出。');
  }

  async function perform(action, callback, errorId = null) {
    if (pending) return;
    pending = action;
    if (errorId) $(errorId).hidden = true;
    renderLocks();
    try {
      await callback();
      await refreshStatus();
    } catch (error) {
      const message = error?.message || '操作未完成，请稍后重试。';
      if (errorId) {
        setText(errorId, message);
        $(errorId).hidden = false;
      }
      showToast(message, true, 0);
    } finally {
      pending = '';
      renderLocks();
    }
  }

  function render() {
    const selected = profile();
    const info = selected?.game;
    const name = profileName();
    setText('launcherVersion', status.appVersion ? `LAUNCHER v${status.appVersion}` : 'TTZL LAUNCHER');
    setText('platformLabel', status.platform ? String(status.platform).toUpperCase() : 'DESKTOP');
    setText('importProfileName', name);

    for (const id of ['ttzl', 'crownless']) {
      const item = status.profiles.find((entry) => entry.id === id);
      const card = $(`profile-${id}`);
      const active = status.activeProfile === id;
      card.classList.toggle('selected', active);
      card.setAttribute('aria-selected', String(active));
      setText(`${id}Version`, versionLabel(item?.game));
    }
    const isCrownless = status.activeProfile === 'crownless';
    const heroTitle = $('heroTitle');
    const titleText = isCrownless ? 'Crownless' : 'TTZL';
    if (heroTitle.dataset.profile !== String(status.activeProfile)) {
      heroTitle.replaceChildren(document.createTextNode(titleText));
      const tag = document.createElement('span');
      tag.textContent = isCrownless ? '二创' : '原版';
      heroTitle.append(tag);
      heroTitle.dataset.profile = String(status.activeProfile);
      heroTitle.classList.toggle('long-title', isCrownless);
    }
    setText('heroKicker', isCrownless ? 'CROWNLESS' : 'TTZL ORIGINAL');
    setText('heroDescription', isCrownless ? '导入 Crownless 游戏包，保留已有存档。' : '支持原版 APK 更新，保留原来的游戏数据。');
    setText('heroVersion', info ? versionLabel(info) : '等待导入');
    setText('gameFilename', info ? fileName(selected.apkPath) : '未导入游戏包');
    setText('gameFileDescription', info ? '更新时，可替换此文件或重新导入新版游戏包。' : '选择作者发布的 APK 或 APKS。');
    setText('gameFileSize', info ? byteSize(info.bytes) : '—');
    setText('gameFileType', info?.container === 'apks' ? 'APKS' : 'APK');
    const parts = Array.isArray(info?.parts) ? info.parts : [];
    $('metaPartsRow').hidden = !parts.length;
    setText('metaParts', parts.map((part) => `${part.name} · ${byteSize(part.bytes)}\n${part.sha256}`).join('\n\n'));

    setText('gameFilePath', selected?.apkPath || '等待选择游戏文件');
    $('gameFilePath').title = selected?.apkPath || '游戏文件路径';
    $('apkDetails').hidden = !info;
    setText('metaPackage', info?.package || '未识别');
    setText('metaVersionCode', info?.versionCode || '未提供');
    setText('metaAbis', Array.isArray(info?.abis) && info.abis.length ? info.abis.join(' / ') : '未提供');
    setText('metaSdk', info?.minSdk ? `最低 API ${info.minSdk}${info.targetSdk ? ` · 目标 API ${info.targetSdk}` : ''}` : '未提供');
    setText('metaHash', info?.sha256 || '未提供');
    setText('metaSigners', Array.isArray(info?.signers) && info.signers.length ? info.signers.join('\n') : '未识别到签名指纹');

    renderEvents();
    renderWarnings(selected?.warnings);
    setText('logDirectory', status.dataDirectory ? `${String(status.dataDirectory).replace(/[\\/]$/, '')}${String(status.dataDirectory).includes('\\') ? '\\' : '/'}exports` : '等待读取…');
    $('activeSessionPanel').hidden = !status.runActive;
    setText('sessionTitle', status.runActive ? '正在保存运行日志' : '运行日志保存在本机。');
    setText('sessionDescription', status.runActive ? `${name} · 日志保存在本机。` : '需要排查问题时，可导出 ZIP。');
    renderLocks();
  }

  function renderLocks() {
    const info = profile()?.game;
    const locked = mutationsLocked();
    for (const element of document.querySelectorAll('[data-profile], #openImportTop, #openImportCard, #importButton, #browseButton, #apkPathInput, .available-file')) element.disabled = locked;
    const startable = connected && info && bundledReady() && !locked;
    $('startButton').disabled = !startable;
    $('exportButton').disabled = !connected || Boolean(pending || status?.busy);
    $('exportTopButton').disabled = $('exportButton').disabled;
    $('quitButton').disabled = !connected || Boolean(pending || status?.busy);
    $('closeImportButton').disabled = Boolean(pending === 'import' || pending === 'browse');
    $('cancelImportButton').disabled = Boolean(pending === 'import' || pending === 'browse');
    setText('startButtonLabel', status?.runActive ? '游戏运行中' : (pending === 'start' || status?.busy ? '正在准备…' : '开始游戏'));
    const current = runState();
    setText('heroState', current.title);
    setText('runStatusTitle', current.title);
    setText('runStatusBadge', current.badge);
    setText('runStatusDescription', current.description);
    $('runStatusDescription').hidden = !current.description;
    $('runStatusBadge').classList.toggle('good', Boolean(current.good));
    const runtimeError = typeof status?.bundledRuntime?.error === 'string' ? status.bundledRuntime.error : '';
    $('runtimeErrorDetails').hidden = !runtimeError || bundledReady() || Boolean(status?.runActive);
    setText('runtimeErrorMessage', runtimeError);
    setText('connectionTitle', current.title === '运行文件不完整，请重新解压' ? '运行文件不完整' : current.title);
    setText('connectionSubtitle', status?.runActive ? profileName() : '查看运行日志');
    $('connectionDot').className = `status-dot${current.good ? ' good' : ''}${!connected && status ? ' offline' : ''}`;
    setText('launchHint', status?.runActive ? '日志自动保存' : current.title);
    $('launchDot').className = `status-dot${startable || status?.runActive ? ' good' : ''}`;
    $('operationBanner').hidden = !status?.busy && !pending;
    setText('operationText', status?.busy && status.message ? status.message : (pending ? ({ import: '正在检查游戏包…', browse: '请选择 APK 或 APKS 文件…', profile: '正在切换游戏…', start: '正在启动游戏…', export: '正在导出日志…', quit: '正在退出启动器…', 'save-browse': '请选择存档 ZIP…', 'save-preview': '正在读取存档…', 'save-import': '正在处理存档…', 'save-export': '正在导出存档…', 'save-restore': '正在恢复存档…' }[pending] || '正在处理…') : (status?.message || '正在处理…')));
    renderSaveLocks();
  }

  function saveProfile(id) {
    return savesStatus?.profiles?.find((item) => item.id === id) || null;
  }

  function saveSummary(value) {
    if (typeof value === 'string') return value ? [value] : [];
    return Array.isArray(value) ? value.filter((line) => typeof line === 'string' && line) : [];
  }

  function saveTime(value) {
    if (!value) return '';
    const date = new Date(value);
    return Number.isNaN(date.getTime()) ? String(value) : date.toLocaleString('zh-CN', { hour12: false });
  }

  function savePath(value) {
    return String(value || '').trim().replace(/^"(.*)"$/, '$1');
  }

  function saveBackups(id) {
    const item = saveProfile(id);
    const backups = Array.isArray(item?.backups) ? item.backups.filter((backup) => backup && typeof backup.id === 'string' && backup.id) : [];
    if (backups.length) return backups;
    return item?.backup?.available && typeof item.backup.id === 'string' && item.backup.id ? [item.backup] : [];
  }

  function selectedSaveBackup() {
    return saveBackups(saveTransferTarget).find((backup) => backup.id === saveRestoreBackupId) || null;
  }

  function fillSaveSummary(element, lines, warnings = []) {
    const nodes = [];
    for (const line of lines) {
      const item = document.createElement('li');
      item.textContent = line;
      nodes.push(item);
    }
    for (const warning of warnings) {
      const item = document.createElement('li');
      item.className = 'save-summary-warning';
      item.textContent = warning;
      nodes.push(item);
    }
    element.replaceChildren(...nodes);
  }

  async function refreshSaveStatus() {
    if (savesLoading || shuttingDown) return;
    savesLoading = true;
    setText('saveReadState', '正在读取存档…');
    renderSaveLocks();
    try {
      const result = await api('saves/status');
      if (!result || !Array.isArray(result.profiles)) throw new Error('存档信息不完整，请刷新重试。');
      savesStatus = result;
      savesAvailable = true;
      $('saveServiceError').hidden = true;
    } catch (error) {
      savesAvailable = false;
      setText('saveServiceError', error.message || '无法读取存档，请稍后重试。');
      $('saveServiceError').hidden = false;
    } finally {
      savesLoading = false;
      renderSaveStatus();
      renderSaveLocks();
    }
  }

  function renderSaveStatus() {
    setText('saveReadState', savesAvailable ? '已读取本机存档' : '无法读取存档');
    for (const id of ['crownless', 'ttzl']) {
      const item = savesAvailable ? saveProfile(id) : null;
      const known = item && typeof item.hasSave === 'boolean';
      setText(`save-${id}-state`, known ? (item.hasSave ? '已找到存档' : '未找到存档') : '尚未读取');
      fillSaveSummary($(`save-${id}-summary`), known ? saveSummary(item.summary) : [], known ? saveSummary(item.warnings) : []);
      const meta = [];
      if (known && Number.isInteger(item.fileCount) && item.fileCount >= 0) meta.push(`${item.fileCount} 个文件`);
      if (known && item.updatedAt) meta.push(`更新时间：${saveTime(item.updatedAt)}`);
      setText(`save-${id}-meta`, meta.join(' · '));
      $(`save-${id}-meta`).hidden = !meta.length;
      const backup = item ? saveBackups(id)[0] : null;
      setText(`save-${id}-backup`, !item ? '尚未读取备份' : (backup ? (backup.createdAt ? `最近备份：${saveTime(backup.createdAt)}` : '有存档备份') : '暂无存档备份'));
    }
    renderSaveTransfer();
  }

  function saveOperationsLocked() {
    return mutationsLocked() || !savesAvailable || Boolean(savesStatus?.busy);
  }

  function selectSaveProfile(id) {
    if (saveOperationsLocked() || !['ttzl', 'crownless'].includes(id) || $('saveImportDialog').open || $('saveTransferDialog').open) return;
    saveSelectedProfile = id;
    saveImportTarget = '';
    saveImportMode = '';
    savePreview = null;
    renderSaveLocks();
  }

  function saveTransferAvailable(id) {
    const item = saveProfile(id);
    return saveTransferMode === 'restore' ? saveBackups(id).length > 0 : item?.hasSave === true;
  }

  function renderSaveLocks() {
    const locked = saveOperationsLocked();
    if (!saveSelectedProfile && ['ttzl', 'crownless'].includes(status?.activeProfile)) saveSelectedProfile = status.activeProfile;
    for (const element of document.querySelectorAll('[data-save-profile]')) {
      const selected = element.dataset.saveProfile === saveSelectedProfile;
      element.disabled = locked || $('saveImportDialog').open || $('saveTransferDialog').open;
      element.setAttribute('aria-checked', String(selected));
      element.tabIndex = selected || !saveSelectedProfile ? 0 : -1;
      $(`save-profile-${element.dataset.saveProfile}`).classList.toggle('selected', selected);
    }
    const anySave = ['ttzl', 'crownless'].some((id) => saveProfile(id)?.hasSave === true);
    const anyBackup = ['ttzl', 'crownless'].some((id) => saveBackups(id).length > 0);
    $('saveImportOpen').disabled = locked || !saveSelectedProfile;
    $('saveExportOpen').disabled = locked || !anySave;
    $('saveRestoreOpen').disabled = locked || !anyBackup;
    $('saveRefreshButton').disabled = !connected || savesLoading || Boolean(pending);
    $('savesRunningNote').hidden = !status?.runActive;
    $('saveImportRunning').hidden = !status?.runActive;
    $('saveTransferRunning').hidden = !status?.runActive;
    if (status?.runActive && savePreview) {
      savePreview = null;
      setText('saveImportError', '游戏已启动，请退出后重新预览。');
      $('saveImportError').hidden = false;
      renderSaveImportStage();
    }
    for (const element of document.querySelectorAll('[data-save-mode], [data-save-browse], #saveSourcePath, #saveOriginalPath, #saveOriginalCatalog')) element.disabled = locked;
    for (const element of document.querySelectorAll('[data-save-target]')) element.disabled = locked || !saveTransferAvailable(element.dataset.saveTarget);
    $('saveBackupChoice').disabled = locked;
    for (const element of document.querySelectorAll('[data-save-close], #saveImportBack')) element.disabled = pending.startsWith('save-');
    const pathsReady = Boolean(savePath($('saveSourcePath').value)) && (saveImportMode !== 'to-original' || Boolean(savePath($('saveOriginalPath').value)) && originalCatalogs.has($('saveOriginalCatalog').value));
    const validMode = Boolean(saveImportMode && saveImportModes[saveImportMode]?.target === saveImportTarget);
    $('savePreviewButton').disabled = locked || !validMode || !pathsReady;
    $('saveImportConfirm').disabled = locked || !validMode || !savePreview?.canApply;
    $('saveTransferConfirm').disabled = locked || !saveTransferTarget || !saveTransferAvailable(saveTransferTarget) || (saveTransferMode === 'restore' && !selectedSaveBackup());
    setText('savePreviewButton', pending === 'save-preview' ? '正在预览…' : '预览存档');
    setText('saveImportConfirm', pending === 'save-import' ? '正在处理…' : (saveImportMode === 'to-original' ? '保存原版存档' : '导入存档'));
    setText('saveTransferConfirm', pending === 'save-export' || pending === 'save-restore' ? '正在处理…' : (saveTransferMode === 'restore' ? '恢复存档' : '导出存档'));
  }

  function renderSaveImportStage() {
    const chosen = Boolean(saveImportMode);
    const reviewing = Boolean(savePreview);
    const mode = saveImportModes[saveImportMode];
    for (const button of document.querySelectorAll('[data-save-mode]')) button.hidden = saveImportModes[button.dataset.saveMode]?.target !== saveImportTarget;
    setText('saveImportProfileName', labels[saveImportTarget]);
    $('saveModeChoices').hidden = chosen;
    $('saveFileForm').hidden = !chosen || reviewing;
    $('saveOriginalFields').hidden = saveImportMode !== 'to-original';
    $('savePreviewPanel').hidden = !reviewing;
    $('saveImportBack').hidden = !chosen;
    $('savePreviewButton').hidden = !chosen || reviewing;
    $('saveImportConfirm').hidden = !reviewing;
    setText('saveImportTitle', !chosen ? '导入游戏存档' : (reviewing ? (saveImportMode === 'to-original' ? '原版合并预览' : `${labels[saveImportTarget]} 导入预览`) : mode?.title));
    setText('saveSourceLabel', mode?.sourceLabel || '存档 ZIP');
  }

  function openSaveImport() {
    if (saveOperationsLocked() || !saveSelectedProfile) return;
    saveImportTarget = saveSelectedProfile;
    saveImportMode = '';
    savePreview = null;
    $('saveSourcePath').value = '';
    $('saveOriginalPath').value = '';
    $('saveOriginalCatalog').value = '';
    $('saveImportError').hidden = true;
    renderSaveImportStage();
    renderSaveLocks();
    $('saveImportDialog').showModal();
  }

  function chooseSaveImportMode(mode) {
    if (saveOperationsLocked() || !saveImportModes[mode] || saveImportModes[mode].target !== saveImportTarget) return;
    if (saveImportMode !== mode) {
      $('saveSourcePath').value = '';
      $('saveOriginalPath').value = '';
    }
    saveImportMode = mode;
    savePreview = null;
    $('saveImportError').hidden = true;
    const suggested = savesStatus?.suggestedOriginalCatalog;
    $('saveOriginalCatalog').value = mode === 'to-original' && originalCatalogs.has(suggested) ? suggested : '';
    renderSaveImportStage();
    renderSaveLocks();
    $('saveSourcePath').focus();
  }

  function saveValue(value) {
    if (value === null) return '无';
    if (typeof value === 'boolean') return value ? '是' : '否';
    return typeof value === 'string' || typeof value === 'number' ? String(value) : '—';
  }

  function showSavePreview(result) {
    const hasFiles = Array.isArray(result.files);
    const hasProgress = Array.isArray(result.progress);
    const files = hasFiles ? result.files : [];
    const progress = hasProgress ? result.progress : [];
    const validFiles = files.every((item) => item && typeof item.name === 'string' && typeof item.action === 'string');
    const scalar = (value) => value === null || ['string', 'number', 'boolean'].includes(typeof value);
    const validProgress = progress.every((item) => item && typeof item.label === 'string' && scalar(item.before) && scalar(item.after));
    const complete = typeof result.previewId === 'string' && Boolean(result.previewId) && hasFiles && hasProgress && validFiles && validProgress;
    savePreview = { ...result, canApply: complete && result.allowed === true };
    setText('savePreviewSourceInfo', `来源：${saveImportModes[saveImportMode]?.sourceName || '存档'} · ${fileName(savePath($('saveSourcePath').value))}`);
    $('savePreviewSourceInfo').title = savePath($('saveSourcePath').value);
    $('savePreviewOriginalInfo').hidden = saveImportMode !== 'to-original';
    const catalogLabel = $('saveOriginalCatalog').value === 'ttzl-2.9.6' ? 'Purgatory 12.4' : 'Purgatory 11.18.1';
    setText('savePreviewOriginalInfo', `原版：${fileName(savePath($('saveOriginalPath').value))} · ${catalogLabel}`);
    $('savePreviewOriginalInfo').title = savePath($('saveOriginalPath').value);
    const countsOnly = progress.length > 0 && progress.every((item) => item?.before === '—' && typeof item.after === 'number');
    $('saveProgressBeforeLabel').hidden = countsOnly;
    setText('saveProgressBeforeLabel', saveImportMode === 'to-original' ? '原版进度' : '当前');
    setText('saveProgressAfterLabel', countsOnly ? '数量' : (saveImportMode === 'to-original' ? '合并后' : '导入后'));
    const actions = { add: '新增', create: '新增', replace: '替换', keep: '保留', skip: '跳过', merge: '合并', 'merge-progress': '合并进度', remove: '移除', copy: '复制', update: '更新' };
    const fileRows = [];
    for (const item of files) {
      if (!item || typeof item.name !== 'string') continue;
      const row = document.createElement('tr');
      for (const value of [item.name, actions[item.action] || item.action, byteSize(item.bytes)]) {
        const cell = document.createElement('td');
        cell.textContent = saveValue(value);
        row.append(cell);
      }
      fileRows.push(row);
    }
    $('savePreviewFiles').replaceChildren(...fileRows);
    const progressRows = [];
    for (const item of progress) {
      if (!item || typeof item.label !== 'string') continue;
      const row = document.createElement('tr');
      for (const value of countsOnly ? [item.label, item.after] : [item.label, item.before, item.after]) {
        const cell = document.createElement('td');
        cell.textContent = saveValue(value);
        row.append(cell);
      }
      progressRows.push(row);
    }
    $('savePreviewProgress').replaceChildren(...progressRows);
    $('savePreviewFiles').closest('.save-preview-section').hidden = !hasFiles;
    $('savePreviewProgress').closest('.save-preview-section').hidden = !hasProgress;
    $('savePreviewFiles').closest('table').hidden = !files.length;
    $('savePreviewProgress').closest('table').hidden = !progress.length;
    $('saveNoFileChanges').hidden = !hasFiles || Boolean(files.length);
    $('saveNoProgressChanges').hidden = !hasProgress || Boolean(progress.length);
    setText('savePreviewMessage', typeof result.message === 'string' ? result.message : '');
    $('savePreviewMessage').hidden = !result.message;
    const warnings = saveSummary(result.warnings);
    $('savePreviewWarnings').replaceChildren(...warnings.map((warning) => {
      const line = document.createElement('p');
      line.textContent = warning;
      return line;
    }));
    $('savePreviewWarnings').hidden = !warnings.length;
    setText('savePreviewDestination', saveImportMode === 'to-original' ? `另存为 ${typeof result.outputName === 'string' && result.outputName ? result.outputName : 'ew6_savegame_Purgatory.zip'}，两个输入文件保持不变。` : `确认后将导入 ${labels[saveImportTarget]}，并备份导入前的存档。`);
    if (!complete && result.allowed !== false) {
      setText('saveImportError', '预览信息不完整，请重新预览。');
      $('saveImportError').hidden = false;
    } else if (result.allowed !== true) {
      setText('saveImportError', typeof result.message === 'string' && result.message ? result.message : '当前存档无法导入，请检查预览中的说明。');
      $('saveImportError').hidden = false;
    }
    renderSaveImportStage();
    renderSaveLocks();
  }

  function openSaveTransfer(mode) {
    if (saveOperationsLocked()) return;
    saveTransferMode = mode;
    saveTransferTarget = '';
    saveRestoreBackupId = '';
    $('saveTransferError').hidden = true;
    setText('saveTransferTitle', mode === 'restore' ? '恢复导入前存档' : '导出游戏存档');
    setText('saveTransferEyebrow', mode === 'restore' ? 'RESTORE SAVES' : 'EXPORT SAVES');
    renderSaveTransfer();
    renderSaveLocks();
    $('saveTransferDialog').showModal();
  }

  function renderSaveTransfer() {
    if (saveTransferTarget && !saveTransferAvailable(saveTransferTarget)) saveTransferTarget = '';
    if (!selectedSaveBackup()) saveRestoreBackupId = '';
    for (const id of ['crownless', 'ttzl']) {
      const item = savesAvailable ? saveProfile(id) : null;
      const button = document.querySelector(`[data-save-target="${id}"]`);
      button.classList.toggle('selected', saveTransferTarget === id);
      button.setAttribute('aria-pressed', String(saveTransferTarget === id));
      let detail = '尚未读取';
      if (item && saveTransferMode === 'restore') {
        const backups = saveBackups(id);
        detail = backups.length ? `${backups.length} 份备份` : '暂无存档备份';
      }
      else if (item) detail = item.hasSave ? '已找到存档' : '未找到存档';
      setText(`save-target-${id}-detail`, detail);
    }
    const choosingBackup = saveTransferMode === 'restore' && Boolean(saveTransferTarget);
    $('saveBackupField').hidden = !choosingBackup;
    if (choosingBackup) {
      const placeholder = document.createElement('option');
      placeholder.value = '';
      placeholder.textContent = '请选择备份';
      const options = saveBackups(saveTransferTarget).map((backup) => {
        const option = document.createElement('option');
        option.value = backup.id;
        const reason = typeof backup.reason === 'string' ? backup.reason : saveSummary(backup.summary).join(' · ');
        option.textContent = [saveTime(backup.createdAt), reason].filter(Boolean).join(' · ') || '存档备份';
        return option;
      });
      $('saveBackupChoice').replaceChildren(placeholder, ...options);
      $('saveBackupChoice').value = saveRestoreBackupId;
    }
    $('saveTransferReview').hidden = !saveTransferTarget || (choosingBackup && !selectedSaveBackup());
    if (saveTransferTarget) {
      const item = saveProfile(saveTransferTarget);
      const restoring = saveTransferMode === 'restore';
      const backup = selectedSaveBackup();
      const backupSummary = saveSummary(backup?.summary);
      if (!backupSummary.length && typeof backup?.reason === 'string') backupSummary.push(backup.reason);
      if (Number.isInteger(backup?.files)) backupSummary.push(`${backup.files} 个文件`);
      setText('saveTransferReviewTitle', `${labels[saveTransferTarget]}${restoring ? ' · 存档备份' : ''}`);
      fillSaveSummary($('saveTransferSummary'), restoring ? backupSummary : saveSummary(item?.summary));
      setText('saveTransferNote', restoring ? '确认后将用这份备份替换当前存档。' : '将生成可保存的存档 ZIP。');
    }
  }

  async function downloadSaveArchive(result, fallbackName) {
    const signature = new Uint8Array(await result.blob.slice(0, 4).arrayBuffer());
    if (signature.length !== 4 || signature[0] !== 0x50 || signature[1] !== 0x4b || !((signature[2] === 3 && signature[3] === 4) || (signature[2] === 5 && signature[3] === 6) || (signature[2] === 7 && signature[3] === 8))) throw new Error('未收到 ZIP 存档，请重试。');
    let filename = fallbackName;
    const encoded = /filename\*=UTF-8''([^;]+)/i.exec(result.disposition);
    const plain = /filename="?([^";]+)"?/i.exec(result.disposition);
    if (encoded) {
      try { filename = fileName(decodeURIComponent(encoded[1])); } catch (_) { /* Keep the fallback file name. */ }
    } else if (plain) filename = fileName(plain[1]);
    const url = URL.createObjectURL(result.blob);
    const link = document.createElement('a');
    link.href = url;
    link.download = filename;
    document.body.append(link);
    link.click();
    link.remove();
    setTimeout(() => URL.revokeObjectURL(url), 60000);
    return filename;
  }

  function renderWarnings(warnings) {
    const items = Array.isArray(warnings) ? warnings.filter((item) => typeof item === 'string' && item) : [];
    const signature = JSON.stringify(items);
    if ($('profileWarnings').dataset.signature !== signature) {
      $('profileWarnings').dataset.signature = signature;
      $('profileWarnings').replaceChildren(...items.map((warning) => {
        const element = document.createElement('div');
        element.className = 'warning-message';
        element.textContent = warning;
        return element;
      }));
    }
    $('profileWarnings').hidden = !items.length;
  }

  function renderEvents() {
    const events = Array.isArray(status.events) ? status.events : [];
    setText('eventCount', events.length > 99 ? '99+' : events.length);
    setText('eventTotal', events.length);
    $('timelineEmpty').hidden = Boolean(events.length);
    const signature = JSON.stringify(events);
    if (signature === lastEventSignature) return;
    lastEventSignature = signature;
    const fragment = document.createDocumentFragment();
    events.slice().reverse().forEach((event) => {
      const row = document.createElement('li');
      const message = String(event.message || '运行事件');
      if (/失败|错误|error|failed|拒绝|停止覆盖|不兼容/i.test(message)) row.className = 'event-error';
      const time = document.createElement('time');
      const date = new Date(event.time);
      if (event.time && !Number.isNaN(date.getTime())) {
        time.dateTime = date.toISOString();
        time.textContent = date.toLocaleString('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false }).replace(/\//g, '.');
        time.title = date.toLocaleString('zh-CN', { hour12: false });
      } else time.textContent = event.time ? String(event.time) : '时间未记录';
      const marker = document.createElement('span');
      marker.className = 'timeline-marker';
      marker.setAttribute('aria-hidden', 'true');
      const description = document.createElement('span');
      description.className = 'event-message';
      description.textContent = message;
      row.append(time, marker, description);
      fragment.append(row);
    });
    $('timeline').replaceChildren(fragment);
  }

  async function openImport() {
    if (mutationsLocked()) return;
    $('importError').hidden = true;
    $('apkPathInput').value = '';
    setText('importProfileName', profileName());
    $('importDialog').showModal();
    try {
      const result = await api('games');
      games = Array.isArray(result.files) ? result.files : [];
      renderAvailableFiles();
    } catch (error) {
      games = [];
      renderAvailableFiles();
      showToast(error.message, true);
    }
  }

  function renderAvailableFiles() {
    $('availableFilesSection').hidden = games.length === 0;
    setText('availableFilesCount', `${games.length} 个文件`);
    const fragment = document.createDocumentFragment();
    games.forEach((file) => {
      const button = document.createElement('button');
      button.type = 'button';
      button.className = 'available-file';
      button.classList.toggle('selected', $('apkPathInput').value.trim() === file.path);
      button.disabled = mutationsLocked();
      button.append(makeIcon('file'));
      const name = document.createElement('span');
      name.textContent = file.name || fileName(file.path);
      name.title = file.path || name.textContent;
      const size = document.createElement('small');
      size.textContent = byteSize(file.bytes);
      button.append(name, size);
      button.addEventListener('click', () => {
        $('apkPathInput').value = file.path || '';
        renderAvailableFiles();
      });
      fragment.append(button);
    });
    $('availableFilesList').replaceChildren(fragment);
  }

  function closeImport() {
    if (pending === 'import' || pending === 'browse') return;
    $('importDialog').close();
  }

  for (const button of document.querySelectorAll('[data-page]')) button.addEventListener('click', () => showPage(button.dataset.page));
  for (const button of document.querySelectorAll('[data-profile]')) button.addEventListener('click', () => {
    if (mutationsLocked() || button.dataset.profile === status?.activeProfile) return;
    perform('profile', async () => {
      await api('profile', { id: button.dataset.profile });
    });
  });
  window.addEventListener('hashchange', () => showPage(location.hash.slice(1), false));
  $('connectionShortcut').addEventListener('click', () => showPage('history'));
  $('viewLogsButton').addEventListener('click', () => showPage('history'));
  $('exportTopButton').addEventListener('click', () => $('exportButton').click());
  $('openImportTop').addEventListener('click', openImport);
  $('openImportCard').addEventListener('click', openImport);
  $('closeImportButton').addEventListener('click', closeImport);
  $('cancelImportButton').addEventListener('click', closeImport);
  $('importDialog').addEventListener('cancel', (event) => {
    if (pending === 'import' || pending === 'browse') event.preventDefault();
  });
  $('apkPathInput').addEventListener('input', () => {
    $('importError').hidden = true;
    renderAvailableFiles();
  });
  $('apkPathInput').addEventListener('keydown', (event) => {
    if (event.key === 'Enter') {
      event.preventDefault();
      $('importButton').click();
    }
  });
  $('browseButton').addEventListener('click', () => perform('browse', async () => {
    const result = await api('browse', {});
    if (typeof result.path === 'string' && result.path) {
      $('apkPathInput').value = result.path;
      renderAvailableFiles();
    }
  }, 'importError'));
  $('importButton').addEventListener('click', () => {
    const path = $('apkPathInput').value.trim().replace(/^"(.*)"$/, '$1');
    if (!path) {
      setText('importError', '请先选择 APK 或 APKS，或粘贴文件的完整路径。');
      $('importError').hidden = false;
      $('apkPathInput').focus();
      return;
    }
    perform('import', async () => {
      await runAsyncOperation('import', { path });
      $('importDialog').close();
      showToast('游戏包已导入。');
    }, 'importError');
  });
  $('saveRefreshButton').addEventListener('click', refreshSaveStatus);
  for (const button of document.querySelectorAll('[data-save-profile]')) {
    button.addEventListener('click', () => selectSaveProfile(button.dataset.saveProfile));
    button.addEventListener('keydown', (event) => {
      if (!['ArrowLeft', 'ArrowRight', 'ArrowUp', 'ArrowDown'].includes(event.key) || button.disabled) return;
      event.preventDefault();
      const next = button.dataset.saveProfile === 'ttzl' ? 'crownless' : 'ttzl';
      selectSaveProfile(next);
      document.querySelector(`[data-save-profile="${next}"]`).focus();
    });
  }
  $('saveImportOpen').addEventListener('click', openSaveImport);
  $('saveExportOpen').addEventListener('click', () => openSaveTransfer('export'));
  $('saveRestoreOpen').addEventListener('click', () => openSaveTransfer('restore'));
  for (const button of document.querySelectorAll('[data-save-close]')) button.addEventListener('click', () => {
    if (pending.startsWith('save-')) return;
    $(button.dataset.saveClose).close();
  });
  for (const id of ['saveImportDialog', 'saveTransferDialog']) $(id).addEventListener('cancel', (event) => {
    if (pending.startsWith('save-')) event.preventDefault();
  });
  for (const id of ['saveImportDialog', 'saveTransferDialog']) $(id).addEventListener('close', renderSaveLocks);
  for (const button of document.querySelectorAll('[data-save-mode]')) button.addEventListener('click', () => chooseSaveImportMode(button.dataset.saveMode));
  $('saveImportBack').addEventListener('click', () => {
    if (pending.startsWith('save-')) return;
    if (savePreview) savePreview = null;
    else saveImportMode = '';
    $('saveImportError').hidden = true;
    renderSaveImportStage();
    renderSaveLocks();
  });
  for (const id of ['saveSourcePath', 'saveOriginalPath', 'saveOriginalCatalog']) $(id).addEventListener(id === 'saveOriginalCatalog' ? 'change' : 'input', () => {
    savePreview = null;
    $('saveImportError').hidden = true;
    renderSaveImportStage();
    renderSaveLocks();
  });
  for (const button of document.querySelectorAll('[data-save-browse]')) button.addEventListener('click', () => {
    if (saveOperationsLocked()) return;
    perform('save-browse', async () => {
      const result = await api('browse', { kind: 'zip' });
      if (typeof result.path === 'string' && result.path) $(button.dataset.saveBrowse).value = result.path;
      savePreview = null;
      renderSaveImportStage();
    }, 'saveImportError');
  });
  $('savePreviewButton').addEventListener('click', () => {
    if ($('savePreviewButton').disabled || saveOperationsLocked() || saveImportModes[saveImportMode]?.target !== saveImportTarget) return;
    const request = { mode: saveImportMode, sourcePath: savePath($('saveSourcePath').value) };
    if (saveImportMode === 'to-original') {
      request.originalPath = savePath($('saveOriginalPath').value);
      request.originalCatalog = $('saveOriginalCatalog').value;
      if (!originalCatalogs.has(request.originalCatalog)) return;
    }
    perform('save-preview', async () => {
      const result = await api('saves/preview', request);
      if (!result || typeof result !== 'object' || Array.isArray(result)) throw new Error('没有收到存档预览，请重试。');
      showSavePreview(result);
    }, 'saveImportError');
  });
  $('saveImportConfirm').addEventListener('click', () => {
    if (saveOperationsLocked() || !savePreview?.canApply || saveImportModes[saveImportMode]?.target !== saveImportTarget) return;
    const request = { previewId: savePreview.previewId };
    const toOriginal = saveImportMode === 'to-original';
    const target = saveImportTarget;
    perform('save-import', async () => {
      if (toOriginal) {
        const result = await api('saves/import', request, true);
        await downloadSaveArchive(result, 'ew6_savegame_Purgatory.zip');
        showToast(result.warning || '原版存档 ZIP 已生成。', Boolean(result.warning), result.warning ? 0 : 6500);
      } else {
        const result = await api('saves/import', request);
        if (result.ok !== true) throw new Error(typeof result.message === 'string' ? result.message : '存档导入未完成。');
        showToast(typeof result.message === 'string' && result.message ? result.message : `存档已导入 ${labels[target]}。`);
      }
      $('saveImportDialog').close();
      savePreview = null;
      await refreshSaveStatus();
    }, 'saveImportError');
  });
  for (const button of document.querySelectorAll('[data-save-target]')) button.addEventListener('click', () => {
    if (saveOperationsLocked() || !saveTransferAvailable(button.dataset.saveTarget)) return;
    saveTransferTarget = button.dataset.saveTarget;
    const backups = saveBackups(saveTransferTarget);
    saveRestoreBackupId = (backups.find((backup) => backup.reason === '导入前') || backups[0])?.id || '';
    $('saveTransferError').hidden = true;
    renderSaveTransfer();
    renderSaveLocks();
  });
  $('saveBackupChoice').addEventListener('change', () => {
    saveRestoreBackupId = $('saveBackupChoice').value;
    $('saveTransferError').hidden = true;
    renderSaveTransfer();
    renderSaveLocks();
  });
  $('saveTransferConfirm').addEventListener('click', () => {
    if (saveOperationsLocked() || !saveTransferTarget || !saveTransferAvailable(saveTransferTarget)) return;
    const target = saveTransferTarget;
    const restoring = saveTransferMode === 'restore';
    const backupId = selectedSaveBackup()?.id;
    if (restoring && !backupId) return;
    perform(restoring ? 'save-restore' : 'save-export', async () => {
      if (restoring) {
        const request = { target };
        if (typeof backupId === 'string' && backupId) request.backupId = backupId;
        const result = await api('saves/restore', request);
        if (result.ok !== true) throw new Error(typeof result.message === 'string' ? result.message : '存档恢复未完成。');
        showToast(typeof result.message === 'string' && result.message ? result.message : '存档已恢复。');
      } else {
        const result = await api('saves/export', { target }, true);
        await downloadSaveArchive(result, `${target}-save.zip`);
        showToast(result.warning || '存档 ZIP 已生成。', Boolean(result.warning), result.warning ? 0 : 6500);
      }
      $('saveTransferDialog').close();
      await refreshSaveStatus();
    }, 'saveTransferError');
  });
  $('startButton').addEventListener('click', () => {
    if ($('startButton').disabled) return;
    perform('start', async () => {
      await api('start', {});
      showToast('正在准备启动。');
    });
  });
  $('exportButton').addEventListener('click', () => perform('export', async () => {
    const result = await api('export', {}, true);
    const url = URL.createObjectURL(result.blob);
    const link = document.createElement('a');
    const match = /filename="?([^";]+)"?/i.exec(result.disposition);
    link.href = url;
    link.download = match ? fileName(match[1]) : 'TTZL-diagnostics.zip';
    document.body.append(link);
    link.click();
    link.remove();
    setTimeout(() => URL.revokeObjectURL(url), 60000);
    showToast(`诊断 ZIP 已生成，并保存在：\n${$('logDirectory').textContent}${result.warning ? `\n部分内容未收入：${result.warning}` : ''}`, Boolean(result.warning), result.warning ? 0 : 10000);
  }));
  $('quitButton').addEventListener('click', () => perform('quit', async () => {
    await api('quit', {});
    shuttingDown = true;
    connected = false;
    setText('connectionTitle', '启动器已退出');
    setText('connectionSubtitle', '可以关闭此窗口');
    $('connectionDot').className = 'status-dot offline';
    showToast('启动器已退出，可以关闭此窗口。', false, 0);
  }));

  showPage(location.hash.slice(1) || 'library', false);
  renderLocks();
  refreshStatus();
  setInterval(refreshStatus, 1000);
  setInterval(() => {
    if (connected && !pending && !status?.busy && !status?.runActive && (currentPage === 'saves' || $('saveImportDialog').open || $('saveTransferDialog').open)) refreshSaveStatus();
  }, 3000);
})();
