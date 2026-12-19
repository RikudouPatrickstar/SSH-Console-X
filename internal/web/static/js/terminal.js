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
  var serverId = page.getAttribute('data-server-id') || '';
  var sessionToken = page.getAttribute('data-terminal-session') || '';
  var csrfToken = page.getAttribute('data-csrf') || '';
  var apiBase = '/api/projects/' + encodeURIComponent(projectId) + '/servers/' + encodeURIComponent(serverId) + '/files';

  var container = document.getElementById('terminal');
  var statusEl = document.getElementById('terminal-status');
  var statusText = statusEl ? statusEl.querySelector('.status-text') : null;
  var reconnectButton = document.getElementById('terminal-reconnect');
  var disconnectButton = document.getElementById('terminal-disconnect');

  // 文件面板与传输提示相关元素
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

  // 状态变量
  var socket = null;
  var manualClose = false;
  var failed = false;
  var remoteClosed = false;
  var connected = false;

  var terminalCwd = '';
  var browsePath = '';
  var browseParent = '';
  var panelFollowCwd = true;
  var filesPanelOpen = false;
  var filesLoading = false;
  var filesError = '';
  var fileEntries = [];
  var loadSeq = 0;
  var cwdSeq = 0;
  var cwdRetryTimer = null;
  var cwdRetryCount = 0;
  var commandCwdTimer = null;
  var commandCwdQuietTimer = null;
  var commandCwdFallbackTimer = null;
  var awaitingCommandCwd = false;
  var commandStartCwd = '';
  var lastTerminalOutputAt = 0;

  var uploadQueue = [];
  var activeUploads = 0;
  var maxConcurrentUploads = 2;
  var transferItems = {};
  var transferSeq = 0;
  var dragDepth = 0;

  // 目录与文件图标：内联 SVG，文件夹使用醒目的黄色，便于与普通文件区分。
  var FOLDER_ICON = '<svg viewBox="0 0 24 24" fill="none" xmlns="http://www.w3.org/2000/svg"><path d="M3.5 6.8c0-.9.7-1.6 1.6-1.6h4l1.8 1.9h7.9c.9 0 1.6.7 1.6 1.6v8.7c0 .9-.7 1.6-1.6 1.6H5.1c-.9 0-1.6-.7-1.6-1.6V6.8Z" fill="#fcd34d" stroke="#f59e0b" stroke-width="1.2" stroke-linejoin="round"/><path d="M3.5 9.7h17" stroke="#f59e0b" stroke-width="1.1" opacity=".65"/></svg>';
  var FILE_ICON = '<svg viewBox="0 0 24 24" fill="none" xmlns="http://www.w3.org/2000/svg"><path d="M6.2 4.2c0-.6.5-1.1 1.1-1.1h6.6l4.9 4.9v11.8c0 .6-.5 1.1-1.1 1.1H7.3c-.6 0-1.1-.5-1.1-1.1V4.2Z" fill="#f8fafc" stroke="#94a3b8" stroke-width="1.2" stroke-linejoin="round"/><path d="M13.9 3.4v4.6h4.7" stroke="#94a3b8" stroke-width="1.2" stroke-linejoin="round"/></svg>';

  function setStatus(state, text) {
    if (statusEl) {
      statusEl.setAttribute('data-state', state);
    }
    if (statusText) {
      statusText.textContent = text;
    }
  }

  if (typeof Terminal === 'undefined' || typeof FitAddon === 'undefined') {
    setStatus('error', '组件加载失败');
    container.textContent = '终端组件加载失败，请刷新页面后重试。';
    return;
  }

  // 初始化 xterm.js 终端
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
  terminal.open(container);

  function sendJSON(payload) {
    if (socket && socket.readyState === WebSocket.OPEN) {
      socket.send(JSON.stringify(payload));
    }
  }

  function fitAndResize() {
    try {
      fitAddon.fit();
    } catch (error) {
      return;
    }
    if (socket && socket.readyState === WebSocket.OPEN) {
      sendJSON({ type: 'resize', cols: terminal.cols, rows: terminal.rows });
    }
  }

  function closeSocket() {
    if (!socket) {
      return;
    }
    var oldSocket = socket;
    socket = null;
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

  function setConnected(value) {
    if (connected === value) {
      return;
    }
    connected = value;
    if (!connected) {
      filesLoading = false;
      filesError = '';
      loadSeq++;
      awaitingCommandCwd = false;
      clearCommandCwdTimers();
      hideDropOverlay();
      dragDepth = 0;
    }
    updateConnectionUI();
  }

  function connect() {
    closeSocket();
    manualClose = false;
    failed = false;
    remoteClosed = false;
    setConnected(false);
    setStatus('connecting', '正在连接…');

    var scheme = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    var url = scheme + '//' + window.location.host + '/ws/terminal?project=' + encodeURIComponent(projectId) +
      '&server=' + encodeURIComponent(serverId) + '&session=' + encodeURIComponent(sessionToken);
    socket = new WebSocket(url);
    socket.binaryType = 'arraybuffer';

    socket.onopen = function () {
      setStatus('connecting', '正在进行 SSH 握手…');
      fitAndResize();
    };

    socket.onmessage = function (event) {
      if (typeof event.data === 'string') {
        var message = null;
        try {
          message = JSON.parse(event.data);
        } catch (error) {
          terminal.write(event.data);
          return;
        }
        if (!message || !message.type) {
          return;
        }
        if (message.type === 'connected') {
          failed = false;
          setStatus('connected', '已连接');
          setConnected(true);
          fitAndResize();
          terminal.focus();
          if (filesPanelOpen) {
            if (panelFollowCwd) {
              loadFiles(null);
            } else if (browsePath) {
              loadFiles(browsePath);
            } else {
              loadFiles(null);
            }
          }
        } else if (message.type === 'cwd') {
          if (message.path) {
            setTerminalCwd(message.path, false);
          }
        } else if (message.type === 'error') {
          failed = true;
          setConnected(false);
          setStatus('error', '连接失败');
          terminal.write('\r\n\x1b[31m连接失败：' + message.message + '\x1b[0m\r\n');
        } else if (message.type === 'closed') {
          remoteClosed = true;
          setConnected(false);
          setStatus('closed', '已断开');
          terminal.write('\r\n\x1b[33m' + (message.message || '远程会话已结束') + '\x1b[0m\r\n');
        }
        return;
      }
      // 二进制帧为 SSH 终端输出
      lastTerminalOutputAt = Date.now();
      terminal.write(new Uint8Array(event.data));
      noteTerminalOutput();
    };

    socket.onerror = function () {
      if (!failed) {
        failed = true;
        setConnected(false);
        setStatus('error', '连接异常');
      }
    };

    socket.onclose = function () {
      setConnected(false);
      if (manualClose) {
        setStatus('closed', '已断开');
        return;
      }
      if (failed) {
        setStatus('error', '连接失败');
        return;
      }
      if (remoteClosed) {
        setStatus('closed', '已断开');
        return;
      }
      setStatus('closed', '连接已断开');
      terminal.write('\r\n\x1b[33m连接已断开，可点击右上角“重新连接”。\x1b[0m\r\n');
    };
  }

  // ===== 终端当前目录跟踪 =====

  function setTerminalCwd(newCwd, forceReload) {
    if (!newCwd) {
      return;
    }
    var changed = newCwd !== terminalCwd;
    terminalCwd = newCwd;
    cwdRetryCount = 0;
    updateCwdDisplays();
    if (!filesPanelOpen) {
      return;
    }
    if (panelFollowCwd) {
      if (changed || forceReload) {
        loadFiles(null);
      }
    } else {
      updateModeUI();
    }
  }

  function buildURL(action, params) {
    var query = ['session=' + encodeURIComponent(sessionToken)];
    if (params) {
      Object.keys(params).forEach(function (key) {
        var value = params[key];
        if (value === undefined || value === null) {
          return;
        }
        query.push(encodeURIComponent(key) + '=' + encodeURIComponent(value));
      });
    }
    return apiBase + '/' + action + '?' + query.join('&');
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

  function refreshCwd(options) {
    options = options || {};
    if (!connected || !sessionToken) {
      return Promise.resolve(terminalCwd);
    }
    var seq = ++cwdSeq;
    window.clearTimeout(cwdRetryTimer);
    return requestJSON(buildURL('cwd')).then(function (data) {
      if (seq < cwdSeq) {
        return terminalCwd;
      }
      if (data.cwd) {
        setTerminalCwd(data.cwd, Boolean(options.forceReload));
      }
      return terminalCwd;
    }).catch(function (error) {
      if (seq < cwdSeq) {
        return terminalCwd;
      }
      if (error.code === 'cwd_pending' && cwdRetryCount < 10) {
        cwdRetryCount++;
        cwdRetryTimer = window.setTimeout(function () {
          if (connected) {
            refreshCwd({ silent: true });
          }
        }, 250);
      } else if (!options.silent) {
        cwdRetryCount = 0;
      }
      return terminalCwd;
    });
  }

  // 在终端输入回车后，等待输出短暂安静再刷新当前目录，确保 cd 已执行完成。
  // 若命令长时间运行，则在后续输出到来时继续刷新，直到发现目录变化或超时结束。
  function noteTerminalOutput() {
    lastTerminalOutputAt = Date.now();
    if (!awaitingCommandCwd) {
      return;
    }
    window.clearTimeout(commandCwdTimer);
    commandCwdTimer = null;
    if (commandCwdQuietTimer !== null) {
      return;
    }
    commandCwdQuietTimer = window.setTimeout(checkCommandCwdQuiet, 160);
  }

  function checkCommandCwdQuiet() {
    commandCwdQuietTimer = null;
    if (!awaitingCommandCwd) {
      return;
    }
    var elapsed = Date.now() - lastTerminalOutputAt;
    if (elapsed < 120) {
      commandCwdQuietTimer = window.setTimeout(checkCommandCwdQuiet, 130 - elapsed);
      return;
    }
    refreshCwdForCommand();
  }

  function refreshCwdForCommand() {
    if (!awaitingCommandCwd || !connected) {
      return;
    }
    refreshCwd({ silent: true }).then(function (cwd) {
      if (awaitingCommandCwd && cwd && cwd !== commandStartCwd) {
        awaitingCommandCwd = false;
        clearCommandCwdTimers();
      }
    });
  }

  function clearCommandCwdTimers() {
    window.clearTimeout(commandCwdTimer);
    commandCwdTimer = null;
    window.clearTimeout(commandCwdQuietTimer);
    commandCwdQuietTimer = null;
    window.clearTimeout(commandCwdFallbackTimer);
    commandCwdFallbackTimer = null;
  }

  function scheduleCwdRefreshAfterCommand() {
    clearCommandCwdTimers();
    awaitingCommandCwd = true;
    commandStartCwd = terminalCwd;
    lastTerminalOutputAt = Date.now();
    // 命令完全没有输出时也主动刷新一次。
    commandCwdTimer = window.setTimeout(function () {
      commandCwdTimer = null;
      refreshCwdForCommand();
    }, 600);
    // 兜底：命令长期运行且目录未变化时，结束本轮目录跟踪。
    commandCwdFallbackTimer = window.setTimeout(function () {
      awaitingCommandCwd = false;
      clearCommandCwdTimers();
    }, 15000);
  }

  // ===== 文件面板 =====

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

  function updatePathDisplay() {
    if (!filesPathEl) {
      return;
    }
    var text = browsePath || terminalCwd || '—';
    filesPathEl.textContent = text;
    filesPathEl.title = text;
  }

  function updateCwdDisplays() {
    if (dropTargetPathEl) {
      if (!connected) {
        dropTargetPathEl.textContent = '终端未连接';
      } else {
        dropTargetPathEl.textContent = terminalCwd || '正在获取终端当前目录…';
      }
    }
    if (filesPanelOpen && panelFollowCwd && terminalCwd && !filesLoading) {
      updatePathDisplay();
    }
    updateModeUI();
  }

  function updateModeUI() {
    if (filesModeTagEl) {
      if (!connected) {
        filesModeTagEl.textContent = '终端未连接';
      } else if (panelFollowCwd) {
        filesModeTagEl.textContent = '跟随终端目录';
      } else {
        filesModeTagEl.textContent = '正在浏览其他目录';
      }
    }
    if (filesFollowButton) {
      filesFollowButton.hidden = panelFollowCwd || !connected;
    }
    if (filesUploadButton) {
      filesUploadButton.disabled = !connected || filesLoading;
    }
    if (filesUpButton) {
      filesUpButton.disabled = !connected || filesLoading || !browseParent;
    }
    if (filesRefreshButton) {
      filesRefreshButton.disabled = !connected || filesLoading;
    }
  }

  function updateConnectionUI() {
    if (filesConnectionEl) {
      filesConnectionEl.textContent = connected ? '已连接' : '未连接';
      filesConnectionEl.setAttribute('data-state', connected ? 'connected' : 'disconnected');
    }
    updateCwdDisplays();
    if (filesPanelOpen) {
      renderFileList();
    }
  }

  function loadFiles(requestedPath, retryCount) {
    retryCount = retryCount || 0;
    if (!connected) {
      filesLoading = false;
      filesError = '';
      renderFileList();
      return Promise.resolve();
    }
    if (!sessionToken) {
      filesLoading = false;
      filesError = '缺少终端会话标识，请刷新终端页面后重试。';
      renderFileList();
      return Promise.resolve();
    }
    var seq = ++loadSeq;
    filesLoading = true;
    filesError = '';
    renderFileList();

    var params = {};
    if (requestedPath) {
      params.path = requestedPath;
    }
    return requestJSON(buildURL('list', params)).then(function (data) {
      if (seq !== loadSeq) {
        return;
      }
      filesLoading = false;
      browsePath = data.path || '';
      browseParent = data.parent || '';
      fileEntries = Array.isArray(data.entries) ? data.entries : [];
      if (data.cwd) {
        var changed = data.cwd !== terminalCwd;
        terminalCwd = data.cwd;
        cwdRetryCount = 0;
        updateCwdDisplays();
        if (changed) {
          // 目录列表响应中的终端目录可能已更新，无需再次触发请求。
        }
      }
      if (!requestedPath) {
        panelFollowCwd = true;
      } else {
        panelFollowCwd = browsePath === terminalCwd;
      }
      updatePathDisplay();
      updateModeUI();
      renderFileList();
    }).catch(function (error) {
      if (seq !== loadSeq) {
        return;
      }
      if (error.code === 'terminal_disconnected') {
        filesLoading = false;
        setConnected(false);
      } else if (error.code === 'cwd_pending' && retryCount < 12) {
        // 终端刚连接时 Shell 进程号可能尚未上报，短暂重试等待当前目录就绪。
        filesLoading = true;
        filesError = '';
        renderFileList();
        window.setTimeout(function () {
          if (connected && seq === loadSeq) {
            loadFiles(requestedPath, retryCount + 1);
          }
        }, 250);
      } else {
        filesLoading = false;
        filesError = error.message || '加载目录失败';
        renderFileList();
      }
      updateModeUI();
    });
  }

  function refreshFiles() {
    if (!connected) {
      return;
    }
    if (panelFollowCwd) {
      refreshCwd({ silent: true, forceReload: true });
      loadFiles(null);
    } else if (browsePath) {
      loadFiles(browsePath);
    } else {
      loadFiles(null);
    }
  }

  function followTerminalCwd() {
    panelFollowCwd = true;
    browsePath = terminalCwd;
    updatePathDisplay();
    updateModeUI();
    loadFiles(null);
  }

  function openDirectory(name) {
    var target = joinRemotePath(browsePath, name);
    panelFollowCwd = false;
    updateModeUI();
    loadFiles(target);
  }

  function goToParentDirectory() {
    if (!browseParent) {
      return;
    }
    panelFollowCwd = false;
    updateModeUI();
    loadFiles(browseParent);
  }

  function downloadEntry(entry) {
    if (!connected) {
      return;
    }
    var fullPath = joinRemotePath(browsePath, entry.name);
    var url = buildURL('download', { path: fullPath });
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

  function renderFileList() {
    if (!filesListEl) {
      return;
    }
    filesListEl.textContent = '';
    if (!connected) {
      appendFileEmptyState('终端已断开，请重新连接终端后再管理文件。');
      return;
    }
    if (filesLoading) {
      var loading = document.createElement('div');
      loading.className = 'files-empty files-loading';
      loading.textContent = '正在加载目录…';
      filesListEl.appendChild(loading);
      return;
    }
    if (filesError) {
      var errorBox = document.createElement('div');
      errorBox.className = 'files-empty files-error';
      var errorText = document.createElement('span');
      errorText.textContent = filesError;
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
    if (!fileEntries.length) {
      appendFileEmptyState('当前目录为空，可点击“上传文件”或将文件拖拽到终端上传。');
      return;
    }

    fileEntries.forEach(function (entry) {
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
        downloadButton.disabled = !connected;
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
    panelFollowCwd = true;
    filesError = '';
    updatePathDisplay();
    updateModeUI();
    if (connected) {
      loadFiles(null);
    } else {
      renderFileList();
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

  // ===== upload 与传输记录 =====

  function updateTransferTrayVisibility() {
    if (!transferTray) {
      return;
    }
    transferTray.hidden = Object.keys(transferItems).length === 0;
  }

  function createTransferItem(name) {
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

    var barWrap = document.createElement('div');
    barWrap.className = 'transfer-bar';
    var bar = document.createElement('span');
    bar.className = 'transfer-bar-fill';
    barWrap.appendChild(bar);

    var statusLine = document.createElement('div');
    statusLine.className = 'transfer-status';
    statusLine.textContent = '等待上传…';

    root.appendChild(head);
    root.appendChild(barWrap);
    root.appendChild(statusLine);

    var item = {
      id: id,
      name: name,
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

  function addTransferFailure(name, message) {
    var item = createTransferItem(name);
    setTransferError(item, message, 'error');
  }

  function sendUploadRequest(task, overwrite) {
    return new Promise(function (resolve, reject) {
      var xhr = new XMLHttpRequest();
      task.xhr = xhr;
      var params = { name: task.file.name, overwrite: overwrite ? '1' : '0' };
      if (task.path) {
        params.path = task.path;
      }
      xhr.open('POST', buildURL('upload', params), true);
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
        var abortError = new Error('已取消上传');
        abortError.cancelled = true;
        reject(abortError);
      };
      xhr.send(task.file);
    });
  }

  function startUploadTask(task) {
    activeUploads++;
    task.item.task = task;
    task.item.state = 'uploading';
    setTransferProgress(task.item, 0, '上传中 0%');

    function attempt(overwrite) {
      return sendUploadRequest(task, overwrite).catch(function (error) {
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
      if (filesPanelOpen && connected) {
        var uploadedDir = parentRemotePath(data.path || '');
        if (panelFollowCwd) {
          loadFiles(null);
        } else if (uploadedDir && uploadedDir === browsePath) {
          loadFiles(browsePath);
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
        setConnected(false);
      }
      setTransferError(task.item, error.message || '上传失败', 'error');
    }).then(function () {
      activeUploads--;
      pumpUploadQueue();
    });
  }

  function pumpUploadQueue() {
    while (activeUploads < maxConcurrentUploads && uploadQueue.length > 0) {
      var task = uploadQueue.shift();
      if (task.item.dismissed) {
        continue;
      }
      startUploadTask(task);
    }
  }

  function enqueueUploads(files, targetPath) {
    if (!files || !files.length) {
      return;
    }
    if (!connected) {
      addTransferFailure(files[0].name, '终端未连接，无法上传文件');
      return;
    }
    Array.prototype.forEach.call(files, function (file) {
      var item = createTransferItem(file.name);
      var task = {
        file: file,
        path: targetPath || null,
        item: item,
        xhr: null
      };
      item.task = task;
      uploadQueue.push(task);
    });
    pumpUploadQueue();
  }

  function clearCompletedTransfers() {
    Object.keys(transferItems).forEach(function (id) {
      var item = transferItems[id];
      if (item && item.state !== 'uploading' && item.state !== 'waiting') {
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
    updateCwdDisplays();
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
    if (connected) {
      refreshCwd({ silent: true });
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
    if (!connected) {
      addTransferFailure(files[0].name, '终端未连接，无法上传文件');
      return;
    }
    // 拖拽到终端界面时由服务端按终端当前目录保存，不在前端固定旧路径。
    enqueueUploads(files, null);
    terminal.focus();
  });

  // ===== 事件绑定 =====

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
      if (connected) {
        filesUploadInput.click();
      }
    });
    filesUploadInput.addEventListener('change', function () {
      var files = filesUploadInput.files;
      if (files && files.length) {
        enqueueUploads(files, panelFollowCwd ? null : browsePath);
      }
      filesUploadInput.value = '';
    });
  }
  if (transferClearButton) {
    transferClearButton.addEventListener('click', clearCompletedTransfers);
  }

  // 将键盘输入发送到服务端
  terminal.onData(function (data) {
    sendJSON({ type: 'input', data: data });
    if (data.indexOf('\r') >= 0 || data.indexOf('\n') >= 0) {
      scheduleCwdRefreshAfterCommand();
    }
  });

  if (reconnectButton) {
    reconnectButton.addEventListener('click', function () {
      connect();
      terminal.focus();
    });
  }

  if (disconnectButton) {
    disconnectButton.addEventListener('click', function () {
      manualClose = true;
      closeSocket();
      setConnected(false);
      setStatus('closed', '已断开');
      terminal.focus();
    });
  }

  // 窗口或容器尺寸变化时重新适配终端行列数
  var resizeTimer = null;
  function scheduleFit() {
    window.clearTimeout(resizeTimer);
    resizeTimer = window.setTimeout(fitAndResize, 100);
  }
  window.addEventListener('resize', scheduleFit);
  if (typeof ResizeObserver !== 'undefined') {
    new ResizeObserver(scheduleFit).observe(container);
  }
  window.addEventListener('beforeunload', function () {
    manualClose = true;
    closeSocket();
  });

  updateConnectionUI();
  updatePathDisplay();
  fitAddon.fit();
  terminal.focus();
  connect();
})();
