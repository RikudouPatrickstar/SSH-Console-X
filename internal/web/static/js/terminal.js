(function () {
  'use strict';

  // 浏览器后退或前进从往返缓存恢复页面时强制重新加载，避免继续使用旧界面与旧脚本。
  window.addEventListener('pageshow', function (event) {
    if (event.persisted) {
      window.location.reload();
    }
  });

  var page = document.getElementById('terminal-page');
  if (!page) {
    return;
  }

  var projectId = page.getAttribute('data-project-id') || '';
  var csrfToken = page.getAttribute('data-csrf') || '';
  var backUrl = '/projects/' + encodeURIComponent(projectId);

  // 全局界面元素
  var tabsBar = document.getElementById('terminal-tabs');
  var panesEl = document.getElementById('terminal-panes');
  var activeTitleEl = document.getElementById('terminal-active-title');
  var activeSubtitleEl = document.getElementById('terminal-active-subtitle');
  var statusEl = document.getElementById('terminal-status');
  var statusText = statusEl ? statusEl.querySelector('.status-text') : null;
  var syncButton = document.getElementById('terminal-sync-toggle');
  var syncBanner = document.getElementById('terminal-sync-banner');
  var reconnectAllButton = document.getElementById('terminal-reconnect-all');
  var disconnectAllButton = document.getElementById('terminal-disconnect-all');
  var filesToggleButton = document.getElementById('terminal-files-toggle');
  var filesPanel = document.getElementById('files-panel');
  var filesCloseButton = document.getElementById('files-close');
  var filesUpButton = document.getElementById('files-up');
  var filesRefreshButton = document.getElementById('files-refresh');
  var filesPathEl = document.getElementById('files-path');
  var filesConnectionEl = document.getElementById('files-connection');
  var filesModeTagEl = document.getElementById('files-mode-tag');
  var filesFollowButton = document.getElementById('files-follow');
  var filesUploadButton = document.getElementById('files-upload-btn');
  var filesUploadInput = document.getElementById('files-upload-input');
  var filesListEl = document.getElementById('files-list');
  var dropOverlay = document.getElementById('terminal-drop-overlay');
  var dropTargetPathEl = document.getElementById('drop-target-path');
  var transferTray = document.getElementById('transfer-tray');
  var transferList = document.getElementById('transfer-list');
  var transferClearButton = document.getElementById('transfer-clear');
  var tabDataEl = document.getElementById('terminal-tab-data');
  var tabMetaNodes = tabDataEl ? Array.prototype.slice.call(tabDataEl.querySelectorAll('[data-server-id]')) : [];

  var tabs = [];
  var activeTab = null;
  var syncInputEnabled = false;
  var filesPanelOpen = false;

  var transferItems = {};
  var transferSeq = 0;
  var dragDepth = 0;
  var resizeTimer = null;
  var maxConcurrentUploads = 2;

  // 目录与文件图标：内联 SVG，文件夹使用醒目的黄色，便于与普通文件区分。
  var FOLDER_ICON = '<svg viewBox="0 0 24 24" fill="none" xmlns="http://www.w3.org/2000/svg"><path d="M3.5 6.8c0-.9.7-1.6 1.6-1.6h4l1.8 1.9h7.9c.9 0 1.6.7 1.6 1.6v8.7c0 .9-.7 1.6-1.6 1.6H5.1c-.9 0-1.6-.7-1.6-1.6V6.8Z" fill="#fcd34d" stroke="#f59e0b" stroke-width="1.2" stroke-linejoin="round"/><path d="M3.5 9.7h17" stroke="#f59e0b" stroke-width="1.1" opacity=".65"/></svg>';
  var FILE_ICON = '<svg viewBox="0 0 24 24" fill="none" xmlns="http://www.w3.org/2000/svg"><path d="M6.2 4.2c0-.6.5-1.1 1.1-1.1h6.6l4.9 4.9v11.8c0 .6-.5 1.1-1.1 1.1H7.3c-.6 0-1.1-.5-1.1-1.1V4.2Z" fill="#f8fafc" stroke="#94a3b8" stroke-width="1.2" stroke-linejoin="round"/><path d="M13.9 3.4v4.6h4.7" stroke="#94a3b8" stroke-width="1.4" stroke-linejoin="round"/></svg>';

  if (typeof Terminal === 'undefined' || typeof FitAddon === 'undefined') {
    if (panesEl) {
      panesEl.textContent = '终端组件加载失败，请刷新页面后重试。';
    }
    if (statusText) {
      statusText.textContent = '组件加载失败';
    }
    if (statusEl) {
      statusEl.setAttribute('data-state', 'error');
    }
    return;
  }

  function hasNewline(data) {
    return data.indexOf('\r') >= 0 || data.indexOf('\n') >= 0;
  }

  function sendJSON(tab, payload) {
    if (tab.socket && tab.socket.readyState === WebSocket.OPEN) {
      tab.socket.send(JSON.stringify(payload));
    }
  }

  function sendInput(tab, data) {
    sendJSON(tab, { type: 'input', data: data });
  }

  function buildURL(tab, action, params) {
    var query = ['session=' + encodeURIComponent(tab.token)];
    if (params) {
      Object.keys(params).forEach(function (key) {
        var value = params[key];
        if (value === undefined || value === null) {
          return;
        }
        query.push(encodeURIComponent(key) + '=' + encodeURIComponent(value));
      });
    }
    return tab.apiBase + '/' + action + '?' + query.join('&');
  }

  function requestJSON(url, options) {
    var requestOptions = options || {};
    requestOptions.cache = 'no-store';
    return fetch(url, requestOptions).then(function (response) {
      return response.text().then(function (text) {
        var data = {};
        if (text) {
          try {
            data = JSON.parse(text);
          } catch (error) {
            data = {};
          }
        }
        if (!response.ok) {
          var requestError = new Error(data.error || ('请求失败（HTTP ' + response.status + '）'));
          requestError.status = response.status;
          requestError.code = data.code || '';
          throw requestError;
        }
        return data;
      });
    });
  }

  function formatSize(bytes) {
    if (typeof bytes !== 'number' || isNaN(bytes) || bytes < 0) {
      return '-';
    }
    if (bytes < 1024) {
      return bytes + ' B';
    }
    var units = ['KB', 'MB', 'GB', 'TB'];
    var value = bytes;
    var index = -1;
    do {
      value = value / 1024;
      index++;
    } while (value >= 1024 && index < units.length - 1);
    var digits = value >= 100 ? 0 : value >= 10 ? 1 : 2;
    return value.toFixed(digits) + ' ' + units[index];
  }

  function formatTime(milliseconds) {
    if (typeof milliseconds !== 'number' || milliseconds <= 0) {
      return '';
    }
    var date = new Date(milliseconds);
    if (isNaN(date.getTime())) {
      return '';
    }
    function pad(value) {
      return value < 10 ? '0' + value : String(value);
    }
    return date.getFullYear() + '-' + pad(date.getMonth() + 1) + '-' + pad(date.getDate()) + ' ' +
      pad(date.getHours()) + ':' + pad(date.getMinutes());
  }

  function joinRemotePath(dir, name) {
    if (!dir || dir === '/') {
      return '/' + name;
    }
    return dir.replace(/\/+$/, '') + '/' + name;
  }

  function parentRemotePath(fullPath) {
    if (!fullPath) {
      return '';
    }
    var normalized = fullPath.replace(/\/+$/, '');
    var index = normalized.lastIndexOf('/');
    if (index <= 0) {
      return '/';
    }
    return normalized.slice(0, index);
  }

  // ===== 标签与页面状态 =====

  function updateSummary() {
    var total = tabs.length;
    var connectedCount = tabs.filter(function (tab) {
      return tab.connected;
    }).length;
    var connectingCount = tabs.filter(function (tab) {
      return tab.status === 'connecting';
    }).length;
    var state = 'error';
    if (total > 0 && connectedCount === total) {
      state = 'connected';
    } else if (connectedCount > 0 || connectingCount > 0) {
      state = 'connecting';
    }
    if (statusEl) {
      statusEl.setAttribute('data-state', state);
    }
    if (statusText) {
      statusText.textContent = '已连接 ' + connectedCount + '/' + total;
    }
    updateSyncBanner();
  }

  function updateSyncBanner() {
    if (!syncBanner) {
      return;
    }
    if (!syncInputEnabled) {
      syncBanner.hidden = true;
      return;
    }
    var participating = tabs.filter(function (tab) {
      return tab.syncEnabled && tab.connected;
    }).length;
    syncBanner.hidden = false;
    syncBanner.textContent = '同步输入已开启：当前 ' + participating +
      ' 台已连接终端参与。在参与同步的终端中输入，按键会同时发送到全部参与同步的已连接终端；点击标签上的「同步」可让该标签退出同步。';
  }

  function updateTabBar() {
    tabs.forEach(function (tab) {
      var isActive = tab === activeTab;
      tab.el.root.classList.toggle('is-active', isActive);
      tab.el.root.setAttribute('aria-selected', isActive ? 'true' : 'false');
      tab.el.root.setAttribute('tabindex', isActive ? '0' : '-1');
      var showSyncControl = syncInputEnabled;
      var joinedSync = syncInputEnabled && tab.syncEnabled;
      tab.el.syncBadge.hidden = !showSyncControl;
      tab.el.syncBadge.classList.toggle('is-synced', joinedSync);
      tab.el.syncBadge.textContent = joinedSync ? '⇄ 同步' : '未同步';
      tab.el.syncBadge.setAttribute('aria-pressed', joinedSync ? 'true' : 'false');
      tab.el.syncBadge.title = joinedSync ? '该标签已加入同步输入，点击退出同步' : '该标签未加入同步输入，点击重新加入同步';
    });
    if (activeTab && tabsBar && activeTab.el.root.scrollIntoView) {
      activeTab.el.root.scrollIntoView({ block: 'nearest', inline: 'nearest' });
    }
  }

  function updateSyncUI() {
    if (syncButton) {
      syncButton.setAttribute('aria-pressed', syncInputEnabled ? 'true' : 'false');
      syncButton.classList.toggle('is-active', syncInputEnabled);
      syncButton.textContent = syncInputEnabled ? '同步输入：开' : '同步输入';
    }
    updateTabBar();
    updateSyncBanner();
  }

  function updateActiveHeader() {
    if (!activeTab) {
      return;
    }
    if (activeTitleEl) {
      activeTitleEl.textContent = activeTab.name;
    }
    if (activeSubtitleEl) {
      activeSubtitleEl.textContent = activeTab.address + ' · 共 ' + tabs.length + ' 个终端';
    }
  }

  function updateTabState(tab, state, text) {
    tab.status = state;
    tab.el.root.setAttribute('data-state', state);
    tab.el.root.setAttribute('aria-label', tab.name + '，' + text);
    tab.el.root.title = tab.name + (tab.address ? '（' + tab.address + '）' : '') + ' · ' + text;
    tab.el.reconnect.hidden = !(state === 'error' || state === 'closed');
    updateSummary();
  }

  // ===== 终端连接 =====

  function closeSocket(tab) {
    if (!tab.socket) {
      return;
    }
    var oldSocket = tab.socket;
    tab.socket = null;
    oldSocket.onopen = null;
    oldSocket.onmessage = null;
    oldSocket.onerror = null;
    oldSocket.onclose = null;
    try {
      oldSocket.close();
    } catch (error) {
      // 忽略关闭异常
    }
  }

  function fitAndResize(tab) {
    if (!tab || tab.closed || tab !== activeTab || tab.paneEl.hidden) {
      return;
    }
    try {
      tab.fitAddon.fit();
    } catch (error) {
      return;
    }
    if (tab.socket && tab.socket.readyState === WebSocket.OPEN) {
      sendJSON(tab, { type: 'resize', cols: tab.terminal.cols, rows: tab.terminal.rows });
    }
  }

  function scheduleFit() {
    window.clearTimeout(resizeTimer);
    resizeTimer = window.setTimeout(function () {
      if (activeTab) {
        fitAndResize(activeTab);
      }
    }, 100);
  }

  function setConnected(tab, value) {
    if (tab.connected === value) {
      return;
    }
    tab.connected = value;
    if (!value) {
      tab.filesLoading = false;
      tab.filesError = '';
      tab.filesLoaded = false;
      tab.loadSeq++;
      tab.awaitingCommandCwd = false;
      clearCommandCwdTimers(tab);
      if (tab === activeTab) {
        hideDropOverlay();
        dragDepth = 0;
      }
    }
    if (tab === activeTab) {
      updateFilesConnectionUI(tab);
      if (filesPanelOpen) {
        renderFileList(tab);
      }
    }
    updateSummary();
  }

  function handleSocketMessage(tab, event) {
    if (typeof event.data === 'string') {
      var message = null;
      try {
        message = JSON.parse(event.data);
      } catch (error) {
        tab.terminal.write(event.data);
        return;
      }
      if (!message || !message.type) {
        return;
      }
      if (message.type === 'connected') {
        tab.failed = false;
        updateTabState(tab, 'connected', '已连接');
        setConnected(tab, true);
        fitAndResize(tab);
        if (tab === activeTab) {
          tab.terminal.focus();
          if (filesPanelOpen) {
            if (tab.panelFollowCwd) {
              loadFiles(tab, null);
            } else if (tab.browsePath) {
              loadFiles(tab, tab.browsePath);
            } else {
              loadFiles(tab, null);
            }
          }
        }
      } else if (message.type === 'cwd') {
        if (message.path) {
          setTerminalCwd(tab, message.path, false);
        }
      } else if (message.type === 'error') {
        tab.failed = true;
        setConnected(tab, false);
        updateTabState(tab, 'error', '连接失败');
        tab.terminal.write('\r\n\x1b[31m连接失败：' + message.message + '\x1b[0m\r\n');
      } else if (message.type === 'closed') {
        tab.remoteClosed = true;
        setConnected(tab, false);
        updateTabState(tab, 'closed', '已断开');
        tab.terminal.write('\r\n\x1b[33m' + (message.message || '远程会话已结束') + '\x1b[0m\r\n');
      }
      return;
    }
    // 二进制帧为 SSH 终端输出
    tab.lastTerminalOutputAt = Date.now();
    tab.terminal.write(new Uint8Array(event.data));
    noteTerminalOutput(tab);
  }

  function connectTab(tab) {
    if (!tab || tab.closed) {
      return;
    }
    closeSocket(tab);
    tab.manualClose = false;
    tab.failed = false;
    tab.remoteClosed = false;
    setConnected(tab, false);
    updateTabState(tab, 'connecting', '正在连接…');

    var scheme = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    var url = scheme + '//' + window.location.host + '/ws/terminal?project=' + encodeURIComponent(projectId) +
      '&server=' + encodeURIComponent(tab.id) + '&session=' + encodeURIComponent(tab.token);
    var socket = new WebSocket(url);
    tab.socket = socket;
    socket.binaryType = 'arraybuffer';

    socket.onopen = function () {
      if (tab.socket !== socket) {
        return;
      }
      updateTabState(tab, 'connecting', '正在进行 SSH 握手…');
      fitAndResize(tab);
    };

    socket.onmessage = function (event) {
      if (tab.socket !== socket) {
        return;
      }
      handleSocketMessage(tab, event);
    };

    socket.onerror = function () {
      if (tab.socket !== socket) {
        return;
      }
      if (!tab.failed) {
        tab.failed = true;
        setConnected(tab, false);
        updateTabState(tab, 'error', '连接异常');
      }
    };

    socket.onclose = function () {
      if (tab.socket !== socket) {
        return;
      }
      setConnected(tab, false);
      if (tab.manualClose) {
        updateTabState(tab, 'closed', '已断开');
        return;
      }
      if (tab.failed) {
        updateTabState(tab, 'error', '连接失败');
        return;
      }
      if (tab.remoteClosed) {
        updateTabState(tab, 'closed', '已断开');
        return;
      }
      updateTabState(tab, 'closed', '连接已断开');
      tab.terminal.write('\r\n\x1b[33m连接已断开，可点击标签上的“↻”或顶部“全部重连”。\x1b[0m\r\n');
    };
  }

  function disconnectTab(tab) {
    if (!tab || tab.closed) {
      return;
    }
    tab.manualClose = true;
    closeSocket(tab);
    setConnected(tab, false);
    updateTabState(tab, 'closed', '已断开');
    if (tab === activeTab && filesPanelOpen) {
      renderFileList(tab);
    }
  }

  function handleTabInput(tab, data) {
    if (tab.closed || !tab.connected) {
      return;
    }
    sendInput(tab, data);
    if (hasNewline(data)) {
      scheduleCwdRefreshAfterCommand(tab);
    }
    if (!syncInputEnabled || !tab.syncEnabled) {
      return;
    }
    tabs.forEach(function (other) {
      if (other === tab || other.closed || !other.connected || !other.syncEnabled) {
        return;
      }
      sendInput(other, data);
      if (hasNewline(data)) {
        scheduleCwdRefreshAfterCommand(other);
      }
    });
  }

  // ===== 终端当前目录跟踪 =====

  function setTerminalCwd(tab, newCwd, forceReload) {
    if (!newCwd) {
      return;
    }
    var changed = newCwd !== tab.terminalCwd;
    tab.terminalCwd = newCwd;
    tab.cwdRetryCount = 0;
    if (changed && tab.panelFollowCwd) {
      tab.filesLoaded = false;
    }
    if (tab !== activeTab) {
      return;
    }
    updateCwdDisplays(tab);
    if (!filesPanelOpen) {
      return;
    }
    if (tab.panelFollowCwd) {
      if (changed || forceReload) {
        loadFiles(tab, null);
      }
    } else {
      updateModeUI(tab);
    }
  }

  function refreshCwd(tab, options) {
    options = options || {};
    if (!tab.connected || !tab.token) {
      return Promise.resolve(tab.terminalCwd);
    }
    var seq = ++tab.cwdSeq;
    window.clearTimeout(tab.cwdRetryTimer);
    tab.cwdRetryTimer = null;
    return requestJSON(buildURL(tab, 'cwd')).then(function (data) {
      if (seq < tab.cwdSeq || tab.closed) {
        return tab.terminalCwd;
      }
      if (data.cwd) {
        setTerminalCwd(tab, data.cwd, Boolean(options.forceReload));
      }
      return tab.terminalCwd;
    }).catch(function (error) {
      if (seq < tab.cwdSeq || tab.closed) {
        return tab.terminalCwd;
      }
      if (error.code === 'cwd_pending' && tab.cwdRetryCount < 10) {
        tab.cwdRetryCount++;
        tab.cwdRetryTimer = window.setTimeout(function () {
          if (tab.connected && !tab.closed) {
            refreshCwd(tab, { silent: true });
          }
        }, 250);
      } else if (!options.silent) {
        tab.cwdRetryCount = 0;
      }
      return tab.terminalCwd;
    });
  }

  // 在终端输入回车后，等待输出短暂安静再刷新当前目录，确保 cd 已执行完成。
  // 若命令长时间运行，则在后续输出到来时继续刷新，直到发现目录变化或超时结束。
  function noteTerminalOutput(tab) {
    tab.lastTerminalOutputAt = Date.now();
    if (!tab.awaitingCommandCwd) {
      return;
    }
    window.clearTimeout(tab.commandCwdTimer);
    tab.commandCwdTimer = null;
    if (tab.commandCwdQuietTimer !== null) {
      return;
    }
    tab.commandCwdQuietTimer = window.setTimeout(function () {
      checkCommandCwdQuiet(tab);
    }, 160);
  }

  function checkCommandCwdQuiet(tab) {
    tab.commandCwdQuietTimer = null;
    if (!tab.awaitingCommandCwd || tab.closed) {
      return;
    }
    var elapsed = Date.now() - tab.lastTerminalOutputAt;
    if (elapsed < 120) {
      tab.commandCwdQuietTimer = window.setTimeout(function () {
        checkCommandCwdQuiet(tab);
      }, 130 - elapsed);
      return;
    }
    refreshCwdForCommand(tab);
  }

  function refreshCwdForCommand(tab) {
    if (!tab.awaitingCommandCwd || !tab.connected || tab.closed) {
      return;
    }
    refreshCwd(tab, { silent: true }).then(function (cwd) {
      if (tab.awaitingCommandCwd && cwd && cwd !== tab.commandStartCwd) {
        tab.awaitingCommandCwd = false;
        clearCommandCwdTimers(tab);
      }
    });
  }

  function clearCommandCwdTimers(tab) {
    window.clearTimeout(tab.commandCwdTimer);
    tab.commandCwdTimer = null;
    window.clearTimeout(tab.commandCwdQuietTimer);
    tab.commandCwdQuietTimer = null;
    window.clearTimeout(tab.commandCwdFallbackTimer);
    tab.commandCwdFallbackTimer = null;
  }

  function scheduleCwdRefreshAfterCommand(tab) {
    clearCommandCwdTimers(tab);
    tab.awaitingCommandCwd = true;
    tab.commandStartCwd = tab.terminalCwd;
    tab.lastTerminalOutputAt = Date.now();
    // 命令完全没有输出时也主动刷新一次。
    tab.commandCwdTimer = window.setTimeout(function () {
      tab.commandCwdTimer = null;
      refreshCwdForCommand(tab);
    }, 600);
    // 兜底：命令长期运行且目录未变化时，结束本轮目录跟踪。
    tab.commandCwdFallbackTimer = window.setTimeout(function () {
      tab.awaitingCommandCwd = false;
      clearCommandCwdTimers(tab);
    }, 15000);
  }

  // ===== 文件面板（始终操作当前活动标签） =====

  function updatePathDisplay(tab) {
    if (tab !== activeTab || !filesPathEl) {
      return;
    }
    var text = tab.browsePath || tab.terminalCwd || '—';
    filesPathEl.textContent = text;
    filesPathEl.title = text;
  }

  function updateCwdDisplays(tab) {
    if (tab !== activeTab) {
      return;
    }
    if (dropTargetPathEl) {
      if (!tab.connected) {
        dropTargetPathEl.textContent = '终端未连接';
      } else {
        dropTargetPathEl.textContent = tab.terminalCwd || '正在获取终端当前目录…';
      }
    }
    updatePathDisplay(tab);
    updateModeUI(tab);
  }

  function updateModeUI(tab) {
    if (tab !== activeTab) {
      return;
    }
    if (filesModeTagEl) {
      if (!tab.connected) {
        filesModeTagEl.textContent = '终端未连接';
      } else if (tab.panelFollowCwd) {
        filesModeTagEl.textContent = '跟随终端目录';
      } else {
        filesModeTagEl.textContent = '正在浏览其他目录';
      }
    }
    if (filesFollowButton) {
      filesFollowButton.hidden = tab.panelFollowCwd || !tab.connected;
    }
    if (filesUploadButton) {
      filesUploadButton.disabled = !tab.connected || tab.filesLoading;
    }
    if (filesUpButton) {
      filesUpButton.disabled = !tab.connected || tab.filesLoading || !tab.browseParent;
    }
    if (filesRefreshButton) {
      filesRefreshButton.disabled = !tab.connected || tab.filesLoading;
    }
  }

  function updateFilesConnectionUI(tab) {
    if (tab !== activeTab) {
      return;
    }
    if (filesConnectionEl) {
      filesConnectionEl.textContent = tab.connected ? '已连接' : '未连接';
      filesConnectionEl.setAttribute('data-state', tab.connected ? 'connected' : 'disconnected');
    }
    updateCwdDisplays(tab);
  }

  function syncFilesPanelToActive() {
    var tab = activeTab;
    if (!tab) {
      return;
    }
    updateFilesConnectionUI(tab);
    updatePathDisplay(tab);
    updateModeUI(tab);
    if (filesPanelOpen) {
      renderFileList(tab);
    }
  }

  function loadFiles(tab, requestedPath, retryCount) {
    retryCount = retryCount || 0;
    if (!tab.connected) {
      tab.filesLoading = false;
      tab.filesError = '';
      if (tab === activeTab && filesPanelOpen) {
        updateModeUI(tab);
        renderFileList(tab);
      }
      return Promise.resolve();
    }
    if (!tab.token) {
      tab.filesLoading = false;
      tab.filesError = '缺少终端会话标识，请刷新终端页面后重试。';
      if (tab === activeTab && filesPanelOpen) {
        updateModeUI(tab);
        renderFileList(tab);
      }
      return Promise.resolve();
    }
    var seq = ++tab.loadSeq;
    tab.filesLoading = true;
    tab.filesError = '';
    if (tab === activeTab) {
      updateModeUI(tab);
      if (filesPanelOpen) {
        renderFileList(tab);
      }
    }

    var params = {};
    if (requestedPath) {
      params.path = requestedPath;
    }
    return requestJSON(buildURL(tab, 'list', params)).then(function (data) {
      if (seq !== tab.loadSeq || tab.closed) {
        return;
      }
      tab.filesLoading = false;
      tab.filesLoaded = true;
      tab.browsePath = data.path || '';
      tab.browseParent = data.parent || '';
      tab.fileEntries = Array.isArray(data.entries) ? data.entries : [];
      if (data.cwd) {
        var changed = data.cwd !== tab.terminalCwd;
        tab.terminalCwd = data.cwd;
        tab.cwdRetryCount = 0;
        if (changed && tab.panelFollowCwd) {
          // 目录列表响应已是最新，后续无需再次请求。
        }
      }
      if (!requestedPath) {
        tab.panelFollowCwd = true;
      } else {
        tab.panelFollowCwd = tab.browsePath === tab.terminalCwd;
      }
      if (tab === activeTab) {
        updateCwdDisplays(tab);
        updatePathDisplay(tab);
        updateModeUI(tab);
        if (filesPanelOpen) {
          renderFileList(tab);
        }
      }
    }).catch(function (error) {
      if (seq !== tab.loadSeq || tab.closed) {
        return;
      }
      if (error.code === 'terminal_disconnected') {
        tab.filesLoading = false;
        setConnected(tab, false);
        if (tab === activeTab && filesPanelOpen) {
          updateModeUI(tab);
          renderFileList(tab);
        }
      } else if (error.code === 'cwd_pending' && retryCount < 12) {
        // 终端刚连接时 Shell 进程号可能尚未上报，短暂重试等待当前目录就绪。
        tab.filesLoading = true;
        tab.filesError = '';
        if (tab === activeTab && filesPanelOpen) {
          updateModeUI(tab);
          renderFileList(tab);
        }
        window.setTimeout(function () {
          if (tab.connected && seq === tab.loadSeq && !tab.closed) {
            loadFiles(tab, requestedPath, retryCount + 1);
          }
        }, 250);
      } else {
        tab.filesLoading = false;
        tab.filesError = error.message || '加载目录失败';
        if (tab === activeTab && filesPanelOpen) {
          updateModeUI(tab);
          renderFileList(tab);
        }
      }
    });
  }

  function refreshFiles() {
    var tab = activeTab;
    if (!tab || !tab.connected) {
      return;
    }
    if (tab.panelFollowCwd) {
      refreshCwd(tab, { silent: true, forceReload: true });
      loadFiles(tab, null);
    } else if (tab.browsePath) {
      loadFiles(tab, tab.browsePath);
    } else {
      loadFiles(tab, null);
    }
  }

  function followTerminalCwd() {
    var tab = activeTab;
    if (!tab) {
      return;
    }
    tab.panelFollowCwd = true;
    tab.browsePath = tab.terminalCwd;
    updatePathDisplay(tab);
    updateModeUI(tab);
    loadFiles(tab, null);
  }

  function openDirectory(name) {
    var tab = activeTab;
    if (!tab) {
      return;
    }
    var target = joinRemotePath(tab.browsePath, name);
    tab.panelFollowCwd = false;
    updateModeUI(tab);
    loadFiles(tab, target);
  }

  function goToParentDirectory() {
    var tab = activeTab;
    if (!tab || !tab.browseParent) {
      return;
    }
    tab.panelFollowCwd = false;
    updateModeUI(tab);
    loadFiles(tab, tab.browseParent);
  }

  function downloadEntry(entry) {
    var tab = activeTab;
    if (!tab || !tab.connected) {
      return;
    }
    var fullPath = joinRemotePath(tab.browsePath, entry.name);
    var url = buildURL(tab, 'download', { path: fullPath });
    // 使用隐藏 iframe 触发浏览器原生下载，避免失败时覆盖当前终端页面。
    var frame = document.createElement('iframe');
    frame.style.display = 'none';
    frame.src = url;
    document.body.appendChild(frame);
    window.setTimeout(function () {
      if (frame.parentNode) {
        frame.parentNode.removeChild(frame);
      }
    }, 60000);
  }

  function appendFileEmptyState(text) {
    var empty = document.createElement('div');
    empty.className = 'files-empty';
    empty.textContent = text;
    filesListEl.appendChild(empty);
  }

  function renderFileList(tab) {
    if (!filesListEl || tab !== activeTab || !filesPanelOpen) {
      return;
    }
    filesListEl.textContent = '';
    if (!tab.connected) {
      appendFileEmptyState('终端已断开，请重新连接终端后再管理文件。');
      return;
    }
    if (tab.filesLoading || (!tab.filesLoaded && !tab.filesError)) {
      var loading = document.createElement('div');
      loading.className = 'files-empty files-loading';
      loading.textContent = '正在加载目录…';
      filesListEl.appendChild(loading);
      return;
    }
    if (tab.filesError) {
      var errorBox = document.createElement('div');
      errorBox.className = 'files-empty files-error';
      var errorText = document.createElement('span');
      errorText.textContent = tab.filesError;
      errorBox.appendChild(errorText);
      var retryButton = document.createElement('button');
      retryButton.type = 'button';
      retryButton.className = 'btn files-retry-btn';
      retryButton.textContent = '重试';
      retryButton.addEventListener('click', refreshFiles);
      errorBox.appendChild(retryButton);
      filesListEl.appendChild(errorBox);
      return;
    }
    if (!tab.fileEntries.length) {
      appendFileEmptyState('当前目录为空，可点击“上传文件”或将文件拖拽到终端上传。');
      return;
    }

    tab.fileEntries.forEach(function (entry) {
      var row;
      if (entry.isDir) {
        row = document.createElement('button');
        row.type = 'button';
        row.className = 'file-row file-row-dir';
        row.title = '打开目录 ' + entry.name;
        row.addEventListener('click', function () {
          openDirectory(entry.name);
        });
      } else {
        row = document.createElement('div');
        row.className = 'file-row file-row-file';
        row.setAttribute('role', 'listitem');
      }

      var icon = document.createElement('span');
      icon.className = 'file-icon ' + (entry.isDir ? 'file-icon-dir' : 'file-icon-file');
      icon.setAttribute('aria-hidden', 'true');
      icon.innerHTML = entry.isDir ? FOLDER_ICON : FILE_ICON;
      row.appendChild(icon);

      var info = document.createElement('span');
      info.className = 'file-info';
      var nameEl = document.createElement('span');
      nameEl.className = 'file-name';
      nameEl.textContent = entry.name;
      nameEl.title = entry.name;
      var metaEl = document.createElement('span');
      metaEl.className = 'file-meta';
      var metaParts = [];
      if (!entry.isDir) {
        metaParts.push(formatSize(entry.size));
      } else {
        metaParts.push('目录');
      }
      var timeText = formatTime(entry.modTime);
      if (timeText) {
        metaParts.push(timeText);
      }
      if (entry.isSymlink) {
        metaParts.push('链接');
      }
      metaEl.textContent = metaParts.join(' · ');
      info.appendChild(nameEl);
      info.appendChild(metaEl);
      row.appendChild(info);

      if (entry.isDir) {
        var arrow = document.createElement('span');
        arrow.className = 'file-go';
        arrow.setAttribute('aria-hidden', 'true');
        arrow.textContent = '›';
        row.appendChild(arrow);
      } else {
        var downloadButton = document.createElement('button');
        downloadButton.type = 'button';
        downloadButton.className = 'file-download-btn';
        downloadButton.textContent = '下载';
        downloadButton.title = '下载 ' + entry.name;
        downloadButton.setAttribute('aria-label', '下载 ' + entry.name);
        downloadButton.disabled = !tab.connected;
        downloadButton.addEventListener('click', function (event) {
          event.stopPropagation();
          downloadEntry(entry);
        });
        row.appendChild(downloadButton);
      }
      filesListEl.appendChild(row);
    });
  }

  function openFilesPanel() {
    if (!filesPanel) {
      return;
    }
    filesPanelOpen = true;
    filesPanel.hidden = false;
    page.classList.add('files-open');
    if (filesToggleButton) {
      filesToggleButton.setAttribute('aria-expanded', 'true');
      filesToggleButton.setAttribute('aria-pressed', 'true');
      filesToggleButton.classList.add('is-active');
    }
    var tab = activeTab;
    if (tab) {
      tab.panelFollowCwd = true;
      tab.filesError = '';
      updatePathDisplay(tab);
      updateModeUI(tab);
      if (tab.connected) {
        loadFiles(tab, null);
      } else {
        renderFileList(tab);
      }
    }
    scheduleFit();
  }

  function closeFilesPanel() {
    if (!filesPanel) {
      return;
    }
    filesPanelOpen = false;
    filesPanel.hidden = true;
    page.classList.remove('files-open');
    if (filesToggleButton) {
      filesToggleButton.setAttribute('aria-expanded', 'false');
      filesToggleButton.setAttribute('aria-pressed', 'false');
      filesToggleButton.classList.remove('is-active');
    }
    scheduleFit();
  }

  // ===== 上传与传输记录 =====

  function updateTransferTrayVisibility() {
    if (!transferTray) {
      return;
    }
    transferTray.hidden = Object.keys(transferItems).length === 0;
  }

  function createTransferItem(tab, name) {
    var id = ++transferSeq;
    var root = document.createElement('div');
    root.className = 'transfer-item';
    root.setAttribute('data-state', 'uploading');

    var head = document.createElement('div');
    head.className = 'transfer-item-head';
    var nameEl = document.createElement('span');
    nameEl.className = 'transfer-name';
    nameEl.textContent = name;
    nameEl.title = name;
    var dismissButton = document.createElement('button');
    dismissButton.type = 'button';
    dismissButton.className = 'transfer-dismiss';
    dismissButton.title = '移除记录';
    dismissButton.setAttribute('aria-label', '移除记录 ' + name);
    dismissButton.textContent = '×';
    head.appendChild(nameEl);
    head.appendChild(dismissButton);

    var originText = tab
      ? tab.name + (tab.address ? ' · ' + tab.address : '')
      : '未知终端';
    var originEl = document.createElement('div');
    originEl.className = 'transfer-origin';
    originEl.textContent = originText;
    originEl.title = '所属服务器：' + originText;

    var barWrap = document.createElement('div');
    barWrap.className = 'transfer-bar';
    var bar = document.createElement('span');
    bar.className = 'transfer-bar-fill';
    barWrap.appendChild(bar);

    var statusLine = document.createElement('div');
    statusLine.className = 'transfer-status';
    statusLine.textContent = '等待上传…';

    root.appendChild(head);
    root.appendChild(originEl);
    root.appendChild(barWrap);
    root.appendChild(statusLine);

    var item = {
      id: id,
      name: name,
      tab: tab,
      root: root,
      bar: bar,
      statusEl: statusLine,
      state: 'waiting',
      dismissed: false,
      task: null
    };
    dismissButton.addEventListener('click', function () {
      removeTransferItem(item);
    });
    transferList.appendChild(root);
    transferItems[id] = item;
    updateTransferTrayVisibility();
    return item;
  }

  function setTransferProgress(item, percent, text) {
    if (!item || item.dismissed) {
      return;
    }
    item.state = 'uploading';
    item.root.setAttribute('data-state', 'uploading');
    item.bar.style.width = Math.max(0, Math.min(100, percent)) + '%';
    if (text) {
      item.statusEl.textContent = text;
    }
  }

  function setTransferSuccess(item, size) {
    if (!item || item.dismissed) {
      return;
    }
    item.state = 'success';
    item.root.setAttribute('data-state', 'success');
    item.bar.style.width = '100%';
    item.statusEl.textContent = '上传成功 · ' + formatSize(size);
    window.setTimeout(function () {
      if (item.state === 'success') {
        removeTransferItem(item);
      }
    }, 6000);
  }

  function setTransferError(item, message, state) {
    if (!item || item.dismissed) {
      return;
    }
    item.state = state || 'error';
    item.root.setAttribute('data-state', item.state);
    item.statusEl.textContent = message;
  }

  function removeTransferItem(item) {
    if (!item) {
      return;
    }
    item.dismissed = true;
    if (item.task && item.task.xhr && item.state === 'uploading') {
      try {
        item.task.xhr.abort();
      } catch (error) {
        // 忽略中止异常
      }
    }
    if (item.root.parentNode) {
      item.root.parentNode.removeChild(item.root);
    }
    delete transferItems[item.id];
    updateTransferTrayVisibility();
  }

  function addTransferFailure(tab, name, message) {
    var item = createTransferItem(tab, name);
    setTransferError(item, message, 'error');
  }

  function sendUploadRequest(tab, task, overwrite) {
    return new Promise(function (resolve, reject) {
      var xhr = new XMLHttpRequest();
      task.xhr = xhr;
      var params = { name: task.file.name, overwrite: overwrite ? '1' : '0' };
      if (task.path) {
        params.path = task.path;
      }
      xhr.open('POST', buildURL(tab, 'upload', params), true);
      xhr.setRequestHeader('X-CSRF-Token', csrfToken);
      xhr.setRequestHeader('Content-Type', 'application/octet-stream');
      xhr.upload.onprogress = function (event) {
        if (event.lengthComputable && event.total > 0) {
          var percent = Math.min(99, Math.floor((event.loaded / event.total) * 100));
          if (!task.item.dismissed) {
            setTransferProgress(task.item, percent, '上传中 ' + percent + '%');
          }
        }
      };
      xhr.onload = function () {
        var data = {};
        try {
          data = JSON.parse(xhr.responseText || '{}');
        } catch (error) {
          data = {};
        }
        if (xhr.status >= 200 && xhr.status < 300) {
          resolve(data);
        } else {
          var requestError = new Error(data.error || ('上传失败（HTTP ' + xhr.status + '）'));
          requestError.status = xhr.status;
          requestError.code = data.code || '';
          reject(requestError);
        }
      };
      xhr.onerror = function () {
        reject(new Error('网络连接异常，上传失败'));
      };
      xhr.onabort = function () {
        var abortError = new Error(task.cancelledByClose ? '标签已关闭，上传已取消' : '已取消上传');
        abortError.cancelled = true;
        reject(abortError);
      };
      xhr.send(task.file);
    });
  }

  function startUploadTask(tab, task) {
    if (task.item.dismissed || tab.closed) {
      return;
    }
    tab.activeUploads++;
    task.item.task = task;
    task.item.state = 'uploading';
    setTransferProgress(task.item, 0, '上传中 0%');

    function attempt(overwrite) {
      return sendUploadRequest(tab, task, overwrite).catch(function (error) {
        if (error.code === 'exists' && !overwrite) {
          if (task.item.dismissed) {
            throw error;
          }
          setTransferProgress(task.item, 0, '同名文件已存在，等待确认…');
          if (window.confirm('目标目录中已存在同名文件“' + task.file.name + '”，是否覆盖？')) {
            return attempt(true);
          }
          var cancelledError = new Error('已取消，未覆盖同名文件');
          cancelledError.cancelled = true;
          throw cancelledError;
        }
        throw error;
      });
    }

    attempt(false).then(function (data) {
      if (task.item.dismissed) {
        return;
      }
      setTransferSuccess(task.item, data.size != null ? data.size : task.file.size);
      if (tab === activeTab && filesPanelOpen && tab.connected) {
        var uploadedDir = parentRemotePath(data.path || '');
        if (tab.panelFollowCwd) {
          loadFiles(tab, null);
        } else if (uploadedDir && uploadedDir === tab.browsePath) {
          loadFiles(tab, tab.browsePath);
        }
      }
    }).catch(function (error) {
      if (task.item.dismissed) {
        return;
      }
      if (error.cancelled) {
        setTransferError(task.item, error.message, 'cancelled');
        return;
      }
      if (error.code === 'terminal_disconnected') {
        setConnected(tab, false);
      }
      setTransferError(task.item, error.message || '上传失败', 'error');
    }).then(function () {
      tab.activeUploads--;
      pumpUploadQueue(tab);
    });
  }

  function pumpUploadQueue(tab) {
    if (!tab || tab.closed) {
      return;
    }
    while (tab.activeUploads < maxConcurrentUploads && tab.uploadQueue.length > 0) {
      var task = tab.uploadQueue.shift();
      if (task.item.dismissed) {
        continue;
      }
      startUploadTask(tab, task);
    }
  }

  function enqueueUploads(tab, files, targetPath) {
    if (!files || !files.length) {
      return;
    }
    if (!tab || !tab.connected) {
      addTransferFailure(tab, files[0].name, '终端未连接，无法上传文件');
      return;
    }
    Array.prototype.forEach.call(files, function (file) {
      var item = createTransferItem(tab, file.name);
      var task = {
        file: file,
        path: targetPath || null,
        item: item,
        xhr: null,
        cancelledByClose: false
      };
      item.task = task;
      tab.uploadQueue.push(task);
    });
    pumpUploadQueue(tab);
  }

  function clearCompletedTransfers() {
    Object.keys(transferItems).forEach(function (id) {
      var item = transferItems[id];
      if (item && item.state !== 'uploading' && item.state !== 'waiting') {
        removeTransferItem(item);
      }
    });
  }

  function cancelTabTransfers(tab) {
    tab.uploadQueue.forEach(function (task) {
      if (task.item) {
        removeTransferItem(task.item);
      }
    });
    tab.uploadQueue = [];
    Object.keys(transferItems).forEach(function (id) {
      var item = transferItems[id];
      if (!item || item.tab !== tab) {
        return;
      }
      if (item.task) {
        item.task.cancelledByClose = true;
      }
      if (item.state === 'uploading' && item.task && item.task.xhr) {
        try {
          item.task.xhr.abort();
        } catch (error) {
          // 忽略中止异常
        }
      } else if (item.state === 'waiting' || item.state === 'success') {
        removeTransferItem(item);
      }
    });
  }

  // ===== 拖拽上传 =====

  function isFileDrag(event) {
    var dataTransfer = event.dataTransfer;
    if (!dataTransfer || !dataTransfer.types) {
      return false;
    }
    for (var i = 0; i < dataTransfer.types.length; i++) {
      if (dataTransfer.types[i] === 'Files') {
        return true;
      }
    }
    return false;
  }

  function showDropOverlay() {
    if (!dropOverlay) {
      return;
    }
    dropOverlay.hidden = false;
    dropOverlay.setAttribute('aria-hidden', 'false');
    if (activeTab) {
      updateCwdDisplays(activeTab);
    }
  }

  function hideDropOverlay() {
    if (!dropOverlay) {
      return;
    }
    dropOverlay.hidden = true;
    dropOverlay.setAttribute('aria-hidden', 'true');
  }

  page.addEventListener('dragenter', function (event) {
    if (!isFileDrag(event)) {
      return;
    }
    event.preventDefault();
    dragDepth++;
    showDropOverlay();
    if (activeTab && activeTab.connected) {
      refreshCwd(activeTab, { silent: true });
    }
  });

  page.addEventListener('dragover', function (event) {
    if (!isFileDrag(event)) {
      return;
    }
    event.preventDefault();
    if (event.dataTransfer) {
      event.dataTransfer.dropEffect = 'copy';
    }
  });

  page.addEventListener('dragleave', function (event) {
    if (!event.relatedTarget || !page.contains(event.relatedTarget)) {
      dragDepth = 0;
      hideDropOverlay();
      return;
    }
    if (!isFileDrag(event)) {
      return;
    }
    dragDepth = Math.max(0, dragDepth - 1);
    if (dragDepth === 0) {
      hideDropOverlay();
    }
  });

  page.addEventListener('drop', function (event) {
    if (!isFileDrag(event)) {
      return;
    }
    event.preventDefault();
    dragDepth = 0;
    hideDropOverlay();
    var files = event.dataTransfer && event.dataTransfer.files ? event.dataTransfer.files : null;
    if (!files || !files.length) {
      return;
    }
    var tab = activeTab;
    if (!tab || !tab.connected) {
      addTransferFailure(tab, files[0].name, '终端未连接，无法上传文件');
      return;
    }
    // 拖拽到终端界面时由服务端按当前标签终端的当前目录保存。
    enqueueUploads(tab, files, null);
    tab.terminal.focus();
  });

  // ===== 标签切换与关闭 =====

  function activateTab(tab, focus) {
    if (!tab || tab.closed) {
      return;
    }
    if (activeTab === tab) {
      if (focus) {
        tab.terminal.focus();
      }
      return;
    }
    if (activeTab) {
      activeTab.paneEl.hidden = true;
    }
    activeTab = tab;
    tab.paneEl.hidden = false;
    updateTabBar();
    updateActiveHeader();
    if (filesPanelOpen && tab.connected && !tab.filesLoaded) {
      if (tab.panelFollowCwd || !tab.browsePath) {
        loadFiles(tab, null);
      } else {
        loadFiles(tab, tab.browsePath);
      }
    }
    syncFilesPanelToActive();
    scheduleFit();
    window.requestAnimationFrame(function () {
      if (activeTab === tab && !tab.closed) {
        fitAndResize(tab);
        if (focus !== false) {
          tab.terminal.focus();
        }
      }
    });
  }

  function closeTab(tab) {
    if (!tab || tab.closed) {
      return;
    }
    if (tabs.length <= 1) {
      tab.closed = true;
      tab.manualClose = true;
      closeSocket(tab);
      window.location.href = backUrl;
      return;
    }
    var index = tabs.indexOf(tab);
    if (index < 0) {
      return;
    }
    tab.closed = true;
    tab.manualClose = true;
    closeSocket(tab);
    cancelTabTransfers(tab);
    if (tab.el.root.parentNode) {
      tab.el.root.parentNode.removeChild(tab.el.root);
    }
    if (tab.paneEl.parentNode) {
      tab.paneEl.parentNode.removeChild(tab.paneEl);
    }
    tabs.splice(index, 1);
    try {
      tab.terminal.dispose();
    } catch (error) {
      // 忽略销毁异常
    }
    if (activeTab === tab) {
      activeTab = null;
      updateSummary();
      updateSyncUI();
      var nextIndex = Math.min(index, tabs.length - 1);
      activateTab(tabs[nextIndex], true);
    } else {
      updateSummary();
      updateSyncUI();
      updateActiveHeader();
      if (filesPanelOpen) {
        syncFilesPanelToActive();
      }
    }
  }

  function toggleSyncInput() {
    if (!syncInputEnabled) {
      if (!window.confirm('开启同步输入后，在任意参与同步的终端中输入的按键都会同时发送到所有参与同步的已连接终端，请确认是否继续。')) {
        return;
      }
      syncInputEnabled = true;
      tabs.forEach(function (tab) {
        tab.syncEnabled = true;
      });
    } else {
      syncInputEnabled = false;
    }
    updateSyncUI();
    if (activeTab) {
      activeTab.terminal.focus();
    }
  }

  function toggleTabSync(tab) {
    if (!syncInputEnabled) {
      return;
    }
    tab.syncEnabled = !tab.syncEnabled;
    updateSyncUI();
  }

  function reconnectAllTabs() {
    tabs.forEach(function (tab) {
      connectTab(tab);
    });
    if (activeTab) {
      activeTab.terminal.focus();
    }
  }

  function disconnectAllTabs() {
    tabs.forEach(function (tab) {
      disconnectTab(tab);
    });
  }

  // ===== 单个终端标签创建 =====

  function createTab(meta) {
    var id = meta.getAttribute('data-server-id') || '';
    var name = meta.getAttribute('data-server-name') || id;
    var address = meta.getAttribute('data-server-address') || '';
    var token = meta.getAttribute('data-terminal-session') || '';
    var apiBase = '/api/projects/' + encodeURIComponent(projectId) + '/servers/' + encodeURIComponent(id) + '/files';

    var paneEl = document.createElement('div');
    paneEl.className = 'terminal-container terminal-pane';
    paneEl.hidden = true;
    paneEl.setAttribute('aria-label', name + ' SSH 终端');
    panesEl.appendChild(paneEl);

    var tabEl = document.createElement('div');
    tabEl.className = 'terminal-tab';
    tabEl.setAttribute('role', 'tab');
    tabEl.setAttribute('tabindex', '-1');
    tabEl.setAttribute('aria-selected', 'false');
    tabEl.setAttribute('data-state', 'connecting');
    tabEl.title = name + (address ? '（' + address + '）' : '');

    var dotEl = document.createElement('span');
    dotEl.className = 'terminal-tab-dot';
    dotEl.setAttribute('aria-hidden', 'true');
    var nameEl = document.createElement('span');
    nameEl.className = 'terminal-tab-name';
    nameEl.textContent = name;
    var syncBadge = document.createElement('button');
    syncBadge.type = 'button';
    syncBadge.className = 'terminal-tab-sync';
    syncBadge.hidden = true;
    syncBadge.textContent = '⇄ 同步';
    syncBadge.title = '该标签未加入同步输入';
    var reconnectButton = document.createElement('button');
    reconnectButton.type = 'button';
    reconnectButton.className = 'terminal-tab-reconnect';
    reconnectButton.hidden = true;
    reconnectButton.textContent = '↻';
    reconnectButton.title = '重新连接';
    reconnectButton.setAttribute('aria-label', '重新连接 ' + name);
    var closeButton = document.createElement('button');
    closeButton.type = 'button';
    closeButton.className = 'terminal-tab-close';
    closeButton.textContent = '×';
    closeButton.title = '关闭终端';
    closeButton.setAttribute('aria-label', '关闭 ' + name + ' 终端');

    tabEl.appendChild(dotEl);
    tabEl.appendChild(nameEl);
    tabEl.appendChild(syncBadge);
    tabEl.appendChild(reconnectButton);
    tabEl.appendChild(closeButton);

    var terminal = new Terminal({
      cursorBlink: true,
      cursorStyle: 'bar',
      fontSize: 14,
      lineHeight: 1.2,
      scrollback: 5000,
      fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, "Liberation Mono", "Noto Sans Mono CJK SC", monospace',
      theme: {
        background: '#0b1220',
        foreground: '#dbe4f0',
        cursor: '#38bdf8',
        cursorAccent: '#0b1220',
        selectionBackground: 'rgba(56, 189, 248, 0.3)',
        black: '#1e293b',
        red: '#f87171',
        green: '#4ade80',
        yellow: '#facc15',
        blue: '#60a5fa',
        magenta: '#c084fc',
        cyan: '#22d3ee',
        white: '#e2e8f0',
        brightBlack: '#64748b',
        brightRed: '#fca5a5',
        brightGreen: '#86efac',
        brightYellow: '#fde047',
        brightBlue: '#93c5fd',
        brightMagenta: '#d8b4fe',
        brightCyan: '#67e8f9',
        brightWhite: '#f8fafc'
      }
    });
    var fitAddon = new FitAddon.FitAddon();
    terminal.loadAddon(fitAddon);
    terminal.open(paneEl);

    var tab = {
      id: id,
      name: name,
      address: address,
      token: token,
      apiBase: apiBase,
      el: {
        root: tabEl,
        dot: dotEl,
        name: nameEl,
        syncBadge: syncBadge,
        reconnect: reconnectButton,
        close: closeButton
      },
      paneEl: paneEl,
      terminal: terminal,
      fitAddon: fitAddon,
      socket: null,
      manualClose: false,
      failed: false,
      remoteClosed: false,
      connected: false,
      status: 'connecting',
      syncEnabled: true,
      closed: false,
      terminalCwd: '',
      browsePath: '',
      browseParent: '',
      panelFollowCwd: true,
      filesLoading: false,
      filesError: '',
      fileEntries: [],
      filesLoaded: false,
      loadSeq: 0,
      cwdSeq: 0,
      cwdRetryTimer: null,
      cwdRetryCount: 0,
      commandCwdTimer: null,
      commandCwdQuietTimer: null,
      commandCwdFallbackTimer: null,
      awaitingCommandCwd: false,
      commandStartCwd: '',
      lastTerminalOutputAt: 0,
      uploadQueue: [],
      activeUploads: 0
    };

    tabEl.addEventListener('click', function (event) {
      if (event.target && event.target.closest && event.target.closest('button')) {
        return;
      }
      activateTab(tab, true);
    });
    tabEl.addEventListener('keydown', function (event) {
      if (event.target !== tabEl) {
        return;
      }
      if (event.key === 'Enter' || event.key === ' ') {
        event.preventDefault();
        activateTab(tab, true);
      }
    });
    syncBadge.addEventListener('click', function (event) {
      event.stopPropagation();
      toggleTabSync(tab);
    });
    reconnectButton.addEventListener('click', function (event) {
      event.stopPropagation();
      connectTab(tab);
      if (tab === activeTab) {
        tab.terminal.focus();
      }
    });
    closeButton.addEventListener('click', function (event) {
      event.stopPropagation();
      closeTab(tab);
    });
    terminal.onData(function (data) {
      handleTabInput(tab, data);
    });

    tabsBar.appendChild(tabEl);
    return tab;
  }

  // ===== 事件绑定 =====

  if (syncButton) {
    syncButton.addEventListener('click', toggleSyncInput);
  }
  if (reconnectAllButton) {
    reconnectAllButton.addEventListener('click', reconnectAllTabs);
  }
  if (disconnectAllButton) {
    disconnectAllButton.addEventListener('click', disconnectAllTabs);
  }
  if (filesToggleButton) {
    filesToggleButton.addEventListener('click', function () {
      if (filesPanelOpen) {
        closeFilesPanel();
      } else {
        openFilesPanel();
      }
    });
  }
  if (filesCloseButton) {
    filesCloseButton.addEventListener('click', closeFilesPanel);
  }
  if (filesRefreshButton) {
    filesRefreshButton.addEventListener('click', refreshFiles);
  }
  if (filesUpButton) {
    filesUpButton.addEventListener('click', goToParentDirectory);
  }
  if (filesFollowButton) {
    filesFollowButton.addEventListener('click', followTerminalCwd);
  }
  if (filesUploadButton && filesUploadInput) {
    filesUploadButton.addEventListener('click', function () {
      if (activeTab && activeTab.connected) {
        filesUploadInput.click();
      }
    });
    filesUploadInput.addEventListener('change', function () {
      var tab = activeTab;
      var files = filesUploadInput.files;
      if (tab && files && files.length) {
        enqueueUploads(tab, files, tab.panelFollowCwd ? null : tab.browsePath);
      }
      filesUploadInput.value = '';
    });
  }
  if (transferClearButton) {
    transferClearButton.addEventListener('click', clearCompletedTransfers);
  }

  window.addEventListener('resize', scheduleFit);
  if (typeof ResizeObserver !== 'undefined' && panesEl) {
    new ResizeObserver(scheduleFit).observe(panesEl);
  }
  window.addEventListener('beforeunload', function () {
    tabs.forEach(function (tab) {
      tab.manualClose = true;
      closeSocket(tab);
    });
  });

  // ===== 初始化页面 =====

  tabMetaNodes.forEach(function (meta) {
    tabs.push(createTab(meta));
  });
  if (!tabs.length) {
    window.location.href = backUrl;
    return;
  }
  activateTab(tabs[0], false);
  updateSummary();
  updateSyncUI();
  tabs.forEach(function (tab) {
    connectTab(tab);
  });
})();
