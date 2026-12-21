(function (global) {
  'use strict';

  var ns = global.SSHConsoleTerminal = global.SSHConsoleTerminal || {};

  // initFiles 注册终端目录追踪与远程文件面板相关方法（始终操作当前活动标签）。
  ns.initFiles = function (app) {
    var utils = ns.utils;
    var els = app.els;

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
        return '当前用户 ' + tab.currentUser + '，文件面板使用登录账号 ' + tab.accountUsername + '，已暂停';
      }
      return '';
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
      if (isFilePanelPaused(tab)) {
        return;
      }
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
      updateFilesConnectionUI(tab);
      updatePathDisplay(tab);
      updateModeUI(tab);
      if (app.filesPanelOpen) {
        renderFileList(tab);
      }
    }

    function loadFiles(tab, requestedPath, retryCount) {
      retryCount = retryCount || 0;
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
      tab.filesLoading = true;
      tab.filesError = '';
      if (tab === app.activeTab) {
        updateModeUI(tab);
        if (app.filesPanelOpen) {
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
        if (tab === app.activeTab) {
          updateCwdDisplays(tab);
          updatePathDisplay(tab);
          updateModeUI(tab);
          if (app.filesPanelOpen) {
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
              loadFiles(tab, requestedPath, retryCount + 1);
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

    function downloadEntry(entry) {
      var tab = app.activeTab;
      if (!tab || !tab.connected || isFilePanelPaused(tab)) {
        return;
      }
      var fullPath = utils.joinRemotePath(tab.browsePath, entry.name);
      var url = utils.buildURL(tab, 'download', { path: fullPath });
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
      els.filesListEl.appendChild(empty);
    }

    function renderFileList(tab) {
      if (!els.filesListEl || tab !== app.activeTab || !app.filesPanelOpen) {
        return;
      }
      els.filesListEl.textContent = '';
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
          downloadButton.disabled = !tab.connected || isFilePanelPaused(tab);
          downloadButton.addEventListener('click', function (event) {
            event.stopPropagation();
            downloadEntry(entry);
          });
          row.appendChild(downloadButton);
        }
        els.filesListEl.appendChild(row);
      });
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
      openFilesPanel: openFilesPanel,
      closeFilesPanel: closeFilesPanel
    };
  };
})(window);
