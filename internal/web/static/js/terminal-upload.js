(function (global) {
  'use strict';

  var ns = global.SSHConsoleTerminal = global.SSHConsoleTerminal || {};

  // initUploads 注册上传任务队列、进度托盘与拖拽上传逻辑。
  ns.initUploads = function (app) {
    var utils = ns.utils;
    var els = app.els;
    var transferItems = {};
    var transferSeq = 0;
    var dragDepth = 0;
    var maxConcurrentUploads = 2;

    var confirmOverwrite = function (fileName) {
      var message = '同名文件“' + fileName + '”已存在，是否覆盖？';
      if (global.SSHConsoleModal) {
        return global.SSHConsoleModal.confirm({
          title: '文件已存在',
          message: message,
          confirmText: '覆盖'
        });
      }
      return Promise.resolve(window.confirm(message));
    };

    function updateTransferTrayVisibility() {
      if (!els.transferTray) {
        return;
      }
      els.transferTray.hidden = Object.keys(transferItems).length === 0;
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
      els.transferList.appendChild(root);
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
      item.statusEl.textContent = '上传成功 · ' + utils.formatSize(size);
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
        xhr.open('POST', utils.buildURL(tab, 'upload', params), true);
        xhr.setRequestHeader('X-CSRF-Token', app.csrfToken);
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
            return confirmOverwrite(task.file.name).then(function (confirmed) {
              if (confirmed) {
                return attempt(true);
              }
              var cancelledError = new Error('已取消，未覆盖同名文件');
              cancelledError.cancelled = true;
              throw cancelledError;
            });
          }
          throw error;
        });
      }

      attempt(false).then(function (data) {
        if (task.item.dismissed) {
          return;
        }
        setTransferSuccess(task.item, data.size != null ? data.size : task.file.size);
        if (tab === app.activeTab && app.filesPanelOpen && tab.connected) {
          var uploadedDir = utils.parentRemotePath(data.path || '');
          if (tab.panelFollowCwd) {
            app.files.loadFiles(tab, null);
          } else if (uploadedDir && uploadedDir === tab.browsePath) {
            app.files.loadFiles(tab, tab.browsePath);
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
          app.setConnected(tab, false);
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
        addTransferFailure(tab, files[0].name, '终端未连接，无法上传');
        return;
      }
      if (app.files.isFilePanelPaused(tab)) {
        var pauseText = tab.nestedSSH ? '嵌套 SSH 中，已暂停上传' : '当前用户与登录账号不一致，已暂停上传';
        addTransferFailure(tab, files[0].name, pauseText);
        return;
      }
      var maxMB = app.maxUploadSizeMB;
      var maxBytes = maxMB > 0 ? maxMB * 1024 * 1024 : 0;
      Array.prototype.forEach.call(files, function (file) {
        if (maxBytes > 0 && file.size > maxBytes) {
          addTransferFailure(tab, file.name, '文件大小超过限制（最大支持 ' + maxMB + ' MB）');
          return;
        }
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
      if (!els.dropOverlay) {
        return;
      }
      els.dropOverlay.hidden = false;
      els.dropOverlay.setAttribute('aria-hidden', 'false');
      if (app.activeTab) {
        app.files.updateCwdDisplays(app.activeTab);
      }
    }

    function hideDropOverlay() {
      if (!els.dropOverlay) {
        return;
      }
      els.dropOverlay.hidden = true;
      els.dropOverlay.setAttribute('aria-hidden', 'true');
    }

    function resetDragState() {
      dragDepth = 0;
      hideDropOverlay();
    }

    els.page.addEventListener('dragenter', function (event) {
      if (!isFileDrag(event)) {
        return;
      }
      event.preventDefault();
      if (app.activeTab && app.files.isFilePanelPaused(app.activeTab)) {
        return;
      }
      dragDepth++;
      showDropOverlay();
      if (app.activeTab && app.activeTab.connected) {
        app.files.refreshCwd(app.activeTab, { silent: true });
      }
    });

    els.page.addEventListener('dragover', function (event) {
      if (!isFileDrag(event)) {
        return;
      }
      event.preventDefault();
      if (event.dataTransfer) {
        event.dataTransfer.dropEffect = app.activeTab && app.files.isFilePanelPaused(app.activeTab) ? 'none' : 'copy';
      }
    });

    els.page.addEventListener('dragleave', function (event) {
      if (!event.relatedTarget || !els.page.contains(event.relatedTarget)) {
        resetDragState();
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

    els.page.addEventListener('drop', function (event) {
      if (!isFileDrag(event)) {
        return;
      }
      event.preventDefault();
      resetDragState();
      var files = event.dataTransfer && event.dataTransfer.files ? event.dataTransfer.files : null;
      if (!files || !files.length) {
        return;
      }
      var tab = app.activeTab;
      if (!tab || !tab.connected) {
        addTransferFailure(tab, files[0].name, '终端未连接，无法上传');
        return;
      }
      // 拖拽到终端界面时由服务端按当前标签终端的当前目录保存。
      enqueueUploads(tab, files, null);
      tab.terminal.focus();
    });

    app.uploads = {
      enqueueUploads: enqueueUploads,
      clearCompletedTransfers: clearCompletedTransfers,
      cancelTabTransfers: cancelTabTransfers,
      resetDragState: resetDragState
    };
  };
})(window);
