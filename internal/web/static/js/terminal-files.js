(function (global) {
  'use strict';

  var ns = global.SSHConsoleTerminal = global.SSHConsoleTerminal || {};

  // initFiles 注册终端目录追踪与远程文件面板相关方法（始终操作当前活动标签）。
  ns.initFiles = function (app) {
    var utils = ns.utils;
    var els = app.els;
    // 持续输出的命令执行期间，限制自动目录刷新的最小间隔，避免不断读取和解析大目录。
    var AUTO_DIRECTORY_REFRESH_INTERVAL_MS = 1500;
    // 文件列表首次渲染 40 条，之后每次滚动接近底部再追加 15 条。
    var FILE_INITIAL_RENDER_COUNT = 40;
    var FILE_RENDER_BATCH_SIZE = 15;

    // 嵌套 SSH 或终端当前用户与登录账号不一致时，文件面板与实际终端权限不匹配，需要暂停。
    function isFilePanelPaused(tab) {
      if (!tab) {
        return false;
      }
      return Boolean(tab.nestedSSH || (tab.currentUser && tab.accountUsername && tab.currentUser !== tab.accountUsername));
    }

    // 暂停原因只显示一条，嵌套 SSH 优先于用户切换提示；未连接时不显示。
    function filePanelPauseMessage(tab) {
      if (!tab || !tab.connected) {
        return '';
      }
      if (tab.nestedSSH) {
        return '终端正在运行嵌套 SSH，文件面板已暂停';
      }
      if (tab.currentUser && tab.accountUsername && tab.currentUser !== tab.accountUsername) {
        return '当前用户 ' + tab.currentUser + '，登录账号 ' + tab.accountUsername + '，已暂停文件服务';
      }
      return '';
    }

    var filesNoticeTimer = null;

    // 在文件面板显示一次性错误提示，数秒后自动消失。
    function showFilesNotice(message) {
      if (!els.filesNoticeEl) {
        return;
      }
      window.clearTimeout(filesNoticeTimer);
      filesNoticeTimer = null;
      els.filesNoticeEl.textContent = message || '';
      els.filesNoticeEl.hidden = !message;
      if (message) {
        filesNoticeTimer = window.setTimeout(function () {
          filesNoticeTimer = null;
          els.filesNoticeEl.hidden = true;
        }, 4000);
      }
    }

    function clearPendingDirectoryRefresh(tab) {
      if (!tab) {
        return;
      }
      if (tab.autoDirectoryRefreshTimer !== null && tab.autoDirectoryRefreshTimer !== undefined) {
        window.clearTimeout(tab.autoDirectoryRefreshTimer);
      }
      tab.autoDirectoryRefreshTimer = null;
      tab.autoDirectoryRefreshPending = false;
    }

    // 静默刷新当前目录；命令持续输出时合并请求并限制频率，避免重复读取远端目录和解析列表。
    function requestSilentDirectoryRefresh(tab) {
      if (tab !== app.activeTab || !app.filesPanelOpen || isFilePanelPaused(tab) || !tab.connected) {
        tab.filesLoaded = false;
        clearPendingDirectoryRefresh(tab);
        return;
      }
      var now = Date.now();
      var elapsed = now - (tab.lastAutoDirectoryRefreshAt || 0);
      var wait = AUTO_DIRECTORY_REFRESH_INTERVAL_MS - elapsed;
      if (wait > 0) {
        tab.autoDirectoryRefreshPending = true;
        if (tab.autoDirectoryRefreshTimer === null || tab.autoDirectoryRefreshTimer === undefined) {
          tab.autoDirectoryRefreshTimer = window.setTimeout(function () {
            tab.autoDirectoryRefreshTimer = null;
            if (!tab.autoDirectoryRefreshPending) {
              return;
            }
            tab.autoDirectoryRefreshPending = false;
            if (tab.closed || tab !== app.activeTab || !app.filesPanelOpen || isFilePanelPaused(tab) || !tab.connected) {
              return;
            }
            tab.lastAutoDirectoryRefreshAt = Date.now();
            loadFiles(tab, tab.panelFollowCwd ? null : (tab.browsePath || null), 0, { silent: true });
          }, wait);
        }
        return;
      }
      clearPendingDirectoryRefresh(tab);
      tab.lastAutoDirectoryRefreshAt = now;
      loadFiles(tab, tab.panelFollowCwd ? null : (tab.browsePath || null), 0, { silent: true });
    }

    // 比较两次目录内容是否一致，一致时静默刷新不重建列表 DOM。
    function sameFileEntries(left, right) {
      if (!Array.isArray(left) || !Array.isArray(right) || left.length !== right.length) {
        return false;
      }
      for (var i = 0; i < left.length; i++) {
        var a = left[i] || {};
        var b = right[i] || {};
        if (a.name !== b.name || Boolean(a.isDir) !== Boolean(b.isDir) ||
          Boolean(a.isSymlink) !== Boolean(b.isSymlink) || a.size !== b.size ||
          a.modTime !== b.modTime || a.mode !== b.mode) {
          return false;
        }
      }
      return true;
    }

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
      if (tab !== app.activeTab) {
        return;
      }
      updateCwdDisplays(tab);
      if (!app.filesPanelOpen) {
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
      if (!tab.connected || !tab.token || isFilePanelPaused(tab)) {
        return Promise.resolve(tab.terminalCwd);
      }
      var seq = ++tab.cwdSeq;
      window.clearTimeout(tab.cwdRetryTimer);
      tab.cwdRetryTimer = null;
      return utils.requestJSON(utils.buildURL(tab, 'cwd')).then(function (data) {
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
      if (!tab.awaitingCommandCwd || isFilePanelPaused(tab)) {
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
      // 已开始处理本次命令的刷新，取消无输出兜底定时器，避免同一命令重复刷新。
      window.clearTimeout(tab.commandCwdTimer);
      tab.commandCwdTimer = null;
      // 同一标签同时只允许一个命令刷新请求；期间收到的新输出只标记待补查。
      if (tab.commandRefreshInFlight) {
        tab.commandRefreshPending = true;
        return;
      }
      tab.commandRefreshInFlight = true;
      tab.commandRefreshPending = false;
      var token = tab.commandCwdSeq;
      var previousCwd = tab.terminalCwd;
      refreshCwd(tab, { silent: true }).then(function (cwd) {
        tab.commandRefreshInFlight = false;
        if (token === tab.commandCwdSeq && tab.awaitingCommandCwd) {
          var cwdChanged = Boolean(previousCwd && cwd && cwd !== previousCwd);
          if (cwdChanged) {
            tab.awaitingCommandCwd = false;
            clearCommandCwdTimers(tab);
            clearPendingDirectoryRefresh(tab);
          }
          // 命令可能只修改文件而不改变目录；大目录已关闭自动刷新，切换目录后按新目录重新判断。
          if ((!cwdChanged || !tab.panelFollowCwd) && !tab.fileListTruncated) {
            requestSilentDirectoryRefresh(tab);
          }
        }
        if (tab.awaitingCommandCwd && tab.commandRefreshPending) {
          tab.commandRefreshPending = false;
          refreshCwdForCommand(tab);
        }
      });
    }

    // 用户开始输入下一条命令时停止上一条命令的目录跟踪，避免输入回显反复触发刷新。
    function cancelCommandTracking(tab) {
      tab.awaitingCommandCwd = false;
      tab.commandCwdSeq = (tab.commandCwdSeq || 0) + 1;
      tab.commandRefreshPending = false;
      clearPendingDirectoryRefresh(tab);
      clearCommandCwdTimers(tab);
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
      if (isFilePanelPaused(tab)) {
        return;
      }
      // 当前文件面板保持显示时等待命令结束后静默刷新；其他情况标记为过期，切回时再加载。
      if (!(tab === app.activeTab && app.filesPanelOpen && !isFilePanelPaused(tab))) {
        tab.filesLoaded = false;
      }
      tab.commandCwdSeq = (tab.commandCwdSeq || 0) + 1;
      tab.commandRefreshPending = false;
      clearPendingDirectoryRefresh(tab);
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

    function updatePathDisplay(tab) {
      if (tab !== app.activeTab || !els.filesPathEl) {
        return;
      }
      var text = tab.browsePath || tab.terminalCwd || '—';
      els.filesPathEl.textContent = text;
      els.filesPathEl.title = text;
    }

    function updateCwdDisplays(tab) {
      if (tab !== app.activeTab) {
        return;
      }
      if (els.dropTargetPathEl) {
        if (!tab.connected) {
          els.dropTargetPathEl.textContent = '终端未连接';
        } else {
          els.dropTargetPathEl.textContent = tab.terminalCwd || '正在获取终端当前目录…';
        }
      }
      updatePathDisplay(tab);
      updateModeUI(tab);
    }

    function updateModeUI(tab) {
      if (tab !== app.activeTab) {
        return;
      }
      var paused = isFilePanelPaused(tab);
      var pauseMessage = filePanelPauseMessage(tab);
      if (els.filesModeTagEl) {
        if (!tab.connected) {
          els.filesModeTagEl.textContent = '终端未连接';
        } else if (paused) {
          els.filesModeTagEl.textContent = '原服务器目录';
        } else if (tab.panelFollowCwd) {
          els.filesModeTagEl.textContent = '跟随终端目录';
        } else {
          els.filesModeTagEl.textContent = '正在浏览其他目录';
        }
      }
      if (els.filesPanelWarningEl) {
        els.filesPanelWarningEl.textContent = pauseMessage;
        els.filesPanelWarningEl.hidden = !pauseMessage;
      }
      if (els.filesTruncatedHintEl) {
        els.filesTruncatedHintEl.hidden = !tab.connected || paused || !tab.fileListTruncated;
      }
      if (els.filesFollowButton) {
        els.filesFollowButton.hidden = tab.panelFollowCwd || !tab.connected || paused;
      }
      if (els.filesUploadButton) {
        els.filesUploadButton.disabled = !tab.connected || tab.filesLoading || paused;
      }
      if (els.filesUpButton) {
        els.filesUpButton.disabled = !tab.connected || tab.filesLoading || !tab.browseParent || paused;
      }
      if (els.filesRefreshButton) {
        els.filesRefreshButton.disabled = !tab.connected || tab.filesLoading || paused;
      }
    }

    function updateFilesConnectionUI(tab) {
      if (tab !== app.activeTab) {
        return;
      }
      if (els.filesConnectionEl) {
        els.filesConnectionEl.textContent = tab.connected ? '已连接' : '未连接';
        els.filesConnectionEl.setAttribute('data-state', tab.connected ? 'connected' : 'disconnected');
      }
      updateCwdDisplays(tab);
    }

    function syncFilesPanelToActive() {
      var tab = app.activeTab;
      if (!tab) {
        return;
      }
      showFilesNotice('');
      updateFilesConnectionUI(tab);
      updatePathDisplay(tab);
      updateModeUI(tab);
      if (app.filesPanelOpen) {
        renderFileList(tab);
      }
    }

    function loadFiles(tab, requestedPath, retryCount, options) {
      retryCount = retryCount || 0;
      options = options || {};
      if (!tab.connected || isFilePanelPaused(tab)) {
        tab.filesLoading = false;
        tab.filesError = '';
        if (tab === app.activeTab && app.filesPanelOpen) {
          updateModeUI(tab);
          renderFileList(tab);
        }
        return Promise.resolve();
      }
      if (!tab.token) {
        tab.filesLoading = false;
        tab.filesError = '缺少终端会话标识，请刷新页面。';
        if (tab === app.activeTab && app.filesPanelOpen) {
          updateModeUI(tab);
          renderFileList(tab);
        }
        return Promise.resolve();
      }
      var seq = ++tab.loadSeq;
      var wasLoaded = tab.filesLoaded;
      var silent = Boolean(options.silent);
      if (!silent) {
        tab.fileListTruncated = false;
      }
      tab.filesLoading = true;
      tab.filesError = '';
      if (tab === app.activeTab) {
        updateModeUI(tab);
        if (app.filesPanelOpen && !silent) {
          renderFileList(tab);
        }
      }

      var params = {};
      if (requestedPath) {
        params.path = requestedPath;
      }
      return utils.requestJSON(utils.buildURL(tab, 'list', params)).then(function (data) {
        if (seq !== tab.loadSeq || tab.closed) {
          return;
        }
        var entries = Array.isArray(data.entries) ? data.entries : [];
        var nextPath = data.path || '';
        var nextParent = data.parent || '';
        var unchanged = silent && wasLoaded && tab.browsePath === nextPath && tab.browseParent === nextParent && sameFileEntries(tab.fileEntries, entries);
        tab.filesLoading = false;
        tab.filesLoaded = true;
        tab.fileListTruncated = Boolean(data.truncated);
        tab.browsePath = nextPath;
        tab.browseParent = nextParent;
        tab.fileEntries = entries;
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
        if (tab === app.activeTab) {
          updateCwdDisplays(tab);
          updatePathDisplay(tab);
          updateModeUI(tab);
          if (app.filesPanelOpen && !unchanged) {
            renderFileList(tab);
          }
        }
      }).catch(function (error) {
        if (seq !== tab.loadSeq || tab.closed) {
          return;
        }
        if (error.code === 'terminal_disconnected') {
          tab.filesLoading = false;
          app.setConnected(tab, false);
          if (tab === app.activeTab && app.filesPanelOpen) {
            updateModeUI(tab);
            renderFileList(tab);
          }
        } else if (error.code === 'cwd_pending' && retryCount < 12) {
          // 终端刚连接时 Shell 进程号可能尚未上报，短暂重试等待当前目录就绪。
          tab.filesLoading = true;
          tab.filesError = '';
          if (tab === app.activeTab && app.filesPanelOpen) {
            updateModeUI(tab);
            renderFileList(tab);
          }
          window.setTimeout(function () {
            if (tab.connected && seq === tab.loadSeq && !tab.closed) {
              loadFiles(tab, requestedPath, retryCount + 1, options);
            }
          }, 250);
        } else {
          tab.filesLoading = false;
          tab.filesError = error.message || '加载目录失败';
          if (tab === app.activeTab && app.filesPanelOpen) {
            updateModeUI(tab);
            renderFileList(tab);
          }
        }
      });
    }

    function refreshFiles() {
      var tab = app.activeTab;
      if (!tab || !tab.connected || isFilePanelPaused(tab)) {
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
      var tab = app.activeTab;
      if (!tab || isFilePanelPaused(tab)) {
        return;
      }
      tab.panelFollowCwd = true;
      tab.browsePath = tab.terminalCwd;
      updatePathDisplay(tab);
      updateModeUI(tab);
      loadFiles(tab, null);
    }

    function openDirectory(name) {
      var tab = app.activeTab;
      if (!tab || isFilePanelPaused(tab)) {
        return;
      }
      var target = utils.joinRemotePath(tab.browsePath, name);
      tab.panelFollowCwd = false;
      updateModeUI(tab);
      loadFiles(tab, target);
    }

    function goToParentDirectory() {
      var tab = app.activeTab;
      if (!tab || !tab.browseParent || isFilePanelPaused(tab)) {
        return;
      }
      tab.panelFollowCwd = false;
      updateModeUI(tab);
      loadFiles(tab, tab.browseParent);
    }

    function triggerDownload(tab, fullPath) {
      var url = utils.buildURL(tab, 'download', { path: fullPath });
      // 使用隐藏 iframe 触发浏览器原生下载，避免大文件整块读入内存或在失败时覆盖终端页面。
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

    function downloadEntry(entry) {
      var tab = app.activeTab;
      if (!tab || !tab.connected || isFilePanelPaused(tab)) {
        return;
      }
      var directory = tab.browsePath;
      var fullPath = utils.joinRemotePath(directory, entry.name);
      // 下载前确认文件仍存在，避免列表过期时点击没有任何反馈。
      utils.requestJSON(utils.buildURL(tab, 'stat', { path: fullPath })).then(function (data) {
        if (tab.closed || tab !== app.activeTab || tab.browsePath !== directory || isFilePanelPaused(tab)) {
          return;
        }
        if (data.is_dir) {
          showFilesNotice('暂不支持直接下载目录');
          return;
        }
        showFilesNotice('');
        triggerDownload(tab, fullPath);
      }).catch(function (error) {
        if (tab.closed || tab !== app.activeTab) {
          return;
        }
        showFilesNotice(error.code === 'not_found' ? '文件已不存在，已刷新列表' : (error.message || '下载失败，请重试'));
        if (error.code === 'not_found') {
          refreshFiles();
        }
      });
    }

    function appendFileEmptyState(text) {
      var empty = document.createElement('div');
      empty.className = 'files-empty';
      empty.textContent = text;
      els.filesListEl.appendChild(empty);
    }

    function createFileRow(entry) {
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
      icon.innerHTML = entry.isDir ? utils.FOLDER_ICON : utils.FILE_ICON;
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
        metaParts.push(utils.formatSize(entry.size));
      } else {
        metaParts.push('目录');
      }
      var timeText = utils.formatTime(entry.modTime);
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
        downloadButton.disabled = !app.activeTab || !app.activeTab.connected || isFilePanelPaused(app.activeTab);
        downloadButton.addEventListener('click', function (event) {
          event.stopPropagation();
          downloadEntry(entry);
        });
        row.appendChild(downloadButton);
      }
      return row;
    }

    function updateFileListFooter(tab) {
      var hasMore = tab.renderedFileCount < tab.fileEntries.length;
      if (!hasMore) {
        if (tab.fileListFooterEl && tab.fileListFooterEl.parentNode) {
          tab.fileListFooterEl.parentNode.removeChild(tab.fileListFooterEl);
        }
        tab.fileListFooterEl = null;
        return;
      }
      if (!tab.fileListFooterEl) {
        tab.fileListFooterEl = document.createElement('div');
        tab.fileListFooterEl.className = 'files-more-hint';
        tab.fileListFooterEl.textContent = '继续向下滚动加载更多';
        els.filesListEl.appendChild(tab.fileListFooterEl);
      }
    }

    function appendFileRows(tab, limit) {
      var end = Math.min(tab.fileEntries.length, tab.renderedFileCount + limit);
      if (end <= tab.renderedFileCount) {
        return;
      }
      var fragment = document.createDocumentFragment();
      for (var i = tab.renderedFileCount; i < end; i++) {
        fragment.appendChild(createFileRow(tab.fileEntries[i]));
      }
      if (tab.fileListFooterEl && tab.fileListFooterEl.parentNode === els.filesListEl) {
        els.filesListEl.insertBefore(fragment, tab.fileListFooterEl);
      } else {
        els.filesListEl.appendChild(fragment);
      }
      tab.renderedFileCount = end;
      updateFileListFooter(tab);
    }

    function loadMoreFilesIfNeeded() {
      var tab = app.activeTab;
      if (!tab || !app.filesPanelOpen || tab.closed || tab.filesLoading || isFilePanelPaused(tab)) {
        return;
      }
      if (tab.renderedFileCount >= tab.fileEntries.length) {
        return;
      }
      var list = els.filesListEl;
      if (list.scrollTop + list.clientHeight >= list.scrollHeight - 120) {
        appendFileRows(tab, FILE_RENDER_BATCH_SIZE);
      }
    }

    function renderFileList(tab) {
      if (!els.filesListEl || tab !== app.activeTab || !app.filesPanelOpen) {
        return;
      }
      els.filesListEl.textContent = '';
      tab.fileListFooterEl = null;
      tab.renderedFileCount = 0;
      if (!tab.connected) {
        appendFileEmptyState('终端已断开，请重新连接。');
        return;
      }
      if (isFilePanelPaused(tab)) {
        return;
      }
      if (tab.filesLoading || (!tab.filesLoaded && !tab.filesError)) {
        var loading = document.createElement('div');
        loading.className = 'files-empty files-loading';
        loading.textContent = '正在加载目录…';
        els.filesListEl.appendChild(loading);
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
        els.filesListEl.appendChild(errorBox);
        return;
      }
      if (!tab.fileEntries.length) {
        appendFileEmptyState('当前目录为空，可上传或拖入文件。');
        return;
      }
      appendFileRows(tab, FILE_INITIAL_RENDER_COUNT);
    }

    // 暂停原因出现时终止目录加载并清空状态；原因全部解除后重新加载原服务器目录。
    function syncFilePanelAccess(tab) {
      if (!tab || tab.closed) {
        return;
      }
      var paused = isFilePanelPaused(tab);
      var wasPaused = Boolean(tab.filePanelPaused);
      tab.filePanelPaused = paused;
      if (paused && !wasPaused) {
        tab.loadSeq++;
        tab.cwdSeq++;
        tab.filesLoading = false;
        tab.filesError = '';
        // 标记目录待重新加载，后台标签解除暂停后再切换回来时不会显示旧列表。
        tab.filesLoaded = false;
        tab.awaitingCommandCwd = false;
        window.clearTimeout(tab.cwdRetryTimer);
        tab.cwdRetryTimer = null;
        clearPendingDirectoryRefresh(tab);
        clearCommandCwdTimers(tab);
        if (app.uploads && app.uploads.cancelTabTransfers) {
          app.uploads.cancelTabTransfers(tab);
        }
      }
      if (tab !== app.activeTab) {
        return;
      }
      updateModeUI(tab);
      if (app.filesPanelOpen) {
        renderFileList(tab);
        if (paused) {
          updatePathDisplay(tab);
        } else if (wasPaused) {
          refreshFiles();
        }
      }
    }

    function openFilesPanel() {
      if (!els.filesPanel) {
        return;
      }
      app.filesPanelOpen = true;
      els.filesPanel.hidden = false;
      els.page.classList.add('files-open');
      if (els.filesToggleButton) {
        els.filesToggleButton.setAttribute('aria-expanded', 'true');
        els.filesToggleButton.setAttribute('aria-pressed', 'true');
        els.filesToggleButton.classList.add('is-active');
      }
      var tab = app.activeTab;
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
      app.scheduleFit();
    }

    function closeFilesPanel() {
      if (!els.filesPanel) {
        return;
      }
      app.filesPanelOpen = false;
      els.filesPanel.hidden = true;
      els.page.classList.remove('files-open');
      if (els.filesToggleButton) {
        els.filesToggleButton.setAttribute('aria-expanded', 'false');
        els.filesToggleButton.setAttribute('aria-pressed', 'false');
        els.filesToggleButton.classList.remove('is-active');
      }
      app.scheduleFit();
    }

    app.files = {
      setTerminalCwd: setTerminalCwd,
      refreshCwd: refreshCwd,
      noteTerminalOutput: noteTerminalOutput,
      clearCommandCwdTimers: clearCommandCwdTimers,
      scheduleCwdRefreshAfterCommand: scheduleCwdRefreshAfterCommand,
      cancelCommandTracking: cancelCommandTracking,
      updatePathDisplay: updatePathDisplay,
      updateCwdDisplays: updateCwdDisplays,
      updateModeUI: updateModeUI,
      updateFilesConnectionUI: updateFilesConnectionUI,
      syncFilesPanelToActive: syncFilesPanelToActive,
      isFilePanelPaused: isFilePanelPaused,
      syncFilePanelAccess: syncFilePanelAccess,
      loadFiles: loadFiles,
      refreshFiles: refreshFiles,
      followTerminalCwd: followTerminalCwd,
      goToParentDirectory: goToParentDirectory,
      renderFileList: renderFileList,
      loadMoreFilesIfNeeded: loadMoreFilesIfNeeded,
      openFilesPanel: openFilesPanel,
      closeFilesPanel: closeFilesPanel
    };
  };
})(window);
