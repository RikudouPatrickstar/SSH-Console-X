(function () {
  'use strict';

  // ===== 管理页面导航状态：滚动位置恢复与悬浮提示 =====
  var scrollStorageKey = 'ssh-console-x.management-scroll';
  var scrollPositionTTL = 30 * 60 * 1000;
  var maxScrollEntries = 20;
  var toastRemoveDelay = 180;

  function hasManagementLayout() {
    return Boolean(document.querySelector('.app-header'));
  }

  function readScrollEntries() {
    try {
      var raw = window.sessionStorage.getItem(scrollStorageKey);
      if (!raw) {
        return {};
      }
      var parsed = JSON.parse(raw);
      return parsed && typeof parsed === 'object' && !Array.isArray(parsed) ? parsed : {};
    } catch (error) {
      return {};
    }
  }

  function writeScrollEntries(entries) {
    try {
      window.sessionStorage.setItem(scrollStorageKey, JSON.stringify(entries));
    } catch (error) {
      // 隐私模式或存储被禁用时忽略滚动位置记录。
    }
  }

  function clearSavedScrollPositions() {
    try {
      window.sessionStorage.removeItem(scrollStorageKey);
    } catch (error) {
      // 隐私模式或存储被禁用时无需清理。
    }
  }

  function pruneScrollEntries(entries) {
    var now = Date.now();
    Object.keys(entries).forEach(function (path) {
      var entry = entries[path];
      if (!entry || typeof entry.y !== 'number' || typeof entry.ts !== 'number' || now - entry.ts > scrollPositionTTL) {
        delete entries[path];
      }
    });
    var paths = Object.keys(entries);
    if (paths.length > maxScrollEntries) {
      paths.sort(function (left, right) {
        return entries[left].ts - entries[right].ts;
      });
      paths.slice(0, paths.length - maxScrollEntries).forEach(function (path) {
        delete entries[path];
      });
    }
    return entries;
  }

  function saveCurrentScrollPosition() {
    if (!hasManagementLayout()) {
      return;
    }
    var entries = pruneScrollEntries(readScrollEntries());
    entries[window.location.pathname] = {
      y: Math.max(0, Math.round(window.pageYOffset || document.documentElement.scrollTop || 0)),
      ts: Date.now()
    };
    writeScrollEntries(pruneScrollEntries(entries));
  }

  function consumeSavedScrollPosition(path) {
    var entries = pruneScrollEntries(readScrollEntries());
    var entry = entries[path];
    if (!entry) {
      return null;
    }
    var y = entry.y;
    delete entries[path];
    writeScrollEntries(entries);
    return y;
  }

  function restoreSavedScrollPosition() {
    var y = consumeSavedScrollPosition(window.location.pathname);
    if (y === null || y <= 0) {
      return;
    }
    try {
      window.scrollTo(0, y);
    } catch (error) {
      document.documentElement.scrollTop = y;
    }
    // 部分浏览器会在首帧布局后重置滚动位置，下一帧再校正一次。
    window.requestAnimationFrame(function () {
      if (!window.pageYOffset && !document.documentElement.scrollTop) {
        window.scrollTo(0, y);
      }
    });
  }

  function removeFlashMessageQueryParam() {
    if (!window.history || typeof window.history.replaceState !== 'function' || typeof window.URL !== 'function') {
      return;
    }
    try {
      var url = new URL(window.location.href);
      if (!url.searchParams.has('msg')) {
        return;
      }
      url.searchParams.delete('msg');
      var query = url.searchParams.toString();
      window.history.replaceState(window.history.state, '', url.pathname + (query ? '?' + query : '') + url.hash);
    } catch (error) {
      // 地址栏清理失败不影响提示展示与滚动恢复。
    }
  }

  function syncAppHeaderHeight() {
    var header = document.querySelector('.app-header');
    if (!header) {
      return;
    }
    var height = header.getBoundingClientRect().height;
    if (height > 0) {
      document.documentElement.style.setProperty('--app-header-height', height + 'px');
    }
  }

  function bindPageToast(toast) {
    if (!toast || toast.getAttribute('data-toast-bound') === 'true') {
      return;
    }
    toast.setAttribute('data-toast-bound', 'true');
    var closeButton = toast.querySelector('[data-dismiss-toast]');
    var dismissMs = parseInt(toast.getAttribute('data-toast-dismiss-ms') || '', 10);
    var remaining = dismissMs > 0 ? dismissMs : 0;
    var startedAt = 0;
    var timer = null;
    var dismissed = false;
    var prefersReducedMotion = Boolean(window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches);

    var dismissToast = function () {
      if (dismissed) {
        return;
      }
      dismissed = true;
      if (timer) {
        window.clearTimeout(timer);
        timer = null;
      }
      if (prefersReducedMotion) {
        if (toast.parentNode) {
          toast.parentNode.removeChild(toast);
        }
        return;
      }
      toast.classList.add('is-leaving');
      window.setTimeout(function () {
        if (toast.parentNode) {
          toast.parentNode.removeChild(toast);
        }
      }, toastRemoveDelay);
    };

    var startTimer = function () {
      if (dismissed || timer || remaining <= 0) {
        return;
      }
      startedAt = Date.now();
      timer = window.setTimeout(dismissToast, remaining);
    };

    var pauseTimer = function () {
      if (!timer) {
        return;
      }
      window.clearTimeout(timer);
      timer = null;
      remaining -= Date.now() - startedAt;
      if (remaining < 0) {
        remaining = 0;
      }
    };

    if (closeButton) {
      closeButton.addEventListener('click', dismissToast);
    }
    if (remaining > 0) {
      // 鼠标悬停或键盘聚焦时暂停自动关闭，离开后继续计时。
      toast.addEventListener('mouseenter', pauseTimer);
      toast.addEventListener('mouseleave', startTimer);
      toast.addEventListener('focusin', pauseTimer);
      toast.addEventListener('focusout', startTimer);
      startTimer();
    }
  }

  function initPageToasts() {
    var toasts = Array.prototype.slice.call(document.querySelectorAll('[data-page-toast]'));
    toasts.forEach(bindPageToast);
  }

  // 动态展示页面悬浮提示，沿用服务端渲染提示的结构与关闭行为。
  function showPageToast(message, kind) {
    if (!message) {
      return;
    }
    var region = document.getElementById('page-toast-region');
    if (!region) {
      return;
    }
    var toast = document.createElement('div');
    var isError = kind === 'error';
    toast.className = 'page-toast ' + (isError ? 'page-toast-error' : 'page-toast-success');
    toast.setAttribute('role', isError ? 'alert' : 'status');
    toast.setAttribute('data-page-toast', '');
    if (!isError) {
      toast.setAttribute('data-toast-dismiss-ms', '5000');
    }
    var messageEl = document.createElement('span');
    messageEl.className = 'page-toast-message';
    messageEl.textContent = message;
    toast.appendChild(messageEl);
    var closeButton = document.createElement('button');
    closeButton.type = 'button';
    closeButton.className = 'page-toast-close';
    closeButton.setAttribute('data-dismiss-toast', '');
    closeButton.setAttribute('aria-label', '关闭提示');
    closeButton.title = '关闭提示';
    closeButton.textContent = '×';
    toast.appendChild(closeButton);
    region.appendChild(toast);
    bindPageToast(toast);
  }

  if (hasManagementLayout()) {
    syncAppHeaderHeight();
    restoreSavedScrollPosition();
    window.addEventListener('pagehide', saveCurrentScrollPosition);
    document.addEventListener('visibilitychange', function () {
      if (document.visibilityState === 'hidden') {
        saveCurrentScrollPosition();
      }
    });
  } else {
    // 登录、初始化与独立错误页不恢复管理页位置，避免退出后重新登录回到旧滚动位置。
    clearSavedScrollPositions();
  }
  removeFlashMessageQueryParam();

  // 浏览器后退或前进从往返缓存恢复页面时强制重新加载，确保显示最新界面。
  window.addEventListener('pageshow', function (event) {
    if (event.persisted) {
      window.location.reload();
    }
  });

  // ===== 服务器列表资源使用率监控：按需轮询、刷新与单元格更新 =====
  var METRICS_ICON_CPU = '<svg class="metric-icon" viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="4" y="4" width="8" height="8" rx="1"></rect><path d="M6.5 1.8v2.2M9.5 1.8v2.2M6.5 12v2.2M9.5 12v2.2M1.8 6.5h2.2M1.8 9.5h2.2M12 6.5h2.2M12 9.5h2.2"></path></svg>';
  var METRICS_ICON_MEM = '<svg class="metric-icon" viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><rect x="1.5" y="4.5" width="13" height="7" rx="1.2"></rect><path d="M4.5 7v2M7.5 7v2M10.5 7v2M4 11.5v1.8M8 11.5v1.8M12 11.5v1.8"></path></svg>';
  var METRICS_ICON_DISK = '<svg class="metric-icon" viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><ellipse cx="8" cy="4" rx="5" ry="2.2"></ellipse><path d="M3 4v4c0 1.2 2.2 2.2 5 2.2s5-1 5-2.2V4M3 8v4c0 1.2 2.2 2.2 5 2.2s5-1 5-2.2V8"></path></svg>';
  var METRICS_ICON_STATUS = '<svg class="metrics-status-icon" viewBox="0 0 16 16" width="14" height="14" fill="none" stroke="currentColor" stroke-width="1.3" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M8 2.2 14 13H2L8 2.2Z"></path><path d="M8 6.2v3.2M8 11.4h.01"></path></svg>';

  function escapeMetricsHTML(value) {
    return String(value === undefined || value === null ? '' : value)
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function metricsPercentText(value) {
    if (typeof value !== 'number' || !isFinite(value)) {
      return '—';
    }
    var rounded = Math.round(value * 10) / 10;
    var text = rounded.toFixed(1);
    if (text.slice(-2) === '.0') {
      text = text.slice(0, -2);
    }
    return text + '%';
  }

  function metricsPercentWidth(value) {
    if (typeof value !== 'number' || !isFinite(value)) {
      return 0;
    }
    return Math.max(0, Math.min(100, Math.round(value)));
  }

  function metricsLevel(value) {
    if (value >= 80) {
      return 'red';
    }
    if (value >= 60) {
      return 'yellow';
    }
    return 'green';
  }

  function metricsBytesText(bytes) {
    if (typeof bytes !== 'number' || !isFinite(bytes) || bytes < 0) {
      return '0 B';
    }
    var units = ['B', 'KiB', 'MiB', 'GiB', 'TiB'];
    var value = bytes;
    var index = 0;
    while (value >= 1024 && index < units.length - 1) {
      value = value / 1024;
      index++;
    }
    if (index === 0) {
      return Math.round(value) + ' B';
    }
    return value.toFixed(1) + ' ' + units[index];
  }

  function metricsStatusText(status, errorMessage) {
    switch (status) {
      case 'disabled':
        return { label: '监控已关闭', detail: '已在服务器或全局设置中关闭资源监控' };
      case 'untrusted':
        return { label: '待首次连接', detail: '主机尚未信任，终端首次连接后将开始监控' };
      case 'no_account':
        return { label: '未配置账号', detail: '请先为该服务器配置默认登录账号' };
      case 'incomplete':
        return { label: '账号凭据不完整', detail: '请检查登录密码、私钥内容或私钥口令' };
      case 'unsupported':
        return { label: '不支持', detail: '远端系统不支持或缺少可读的 /proc/stat' };
      case 'pending':
        return { label: '检测中', detail: '正在采集资源使用率…' };
      case 'error':
        return { label: '采集失败', detail: errorMessage || '无法采集资源使用率' };
      default:
        return { label: '检测中', detail: '正在采集资源使用率…' };
    }
  }

  function renderMetricsStatusBlock(statusCode, label, detail) {
    return '<div class="metrics-status metrics-status-' + escapeMetricsHTML(statusCode) + '">' +
      METRICS_ICON_STATUS +
      '<div class="metrics-status-body"><span class="metrics-status-text">' + escapeMetricsHTML(label) + '</span>' +
      (detail ? '<span class="metrics-status-detail">' + escapeMetricsHTML(detail) + '</span>' : '') +
      '</div></div>';
  }

  function renderMetricsCell(metrics) {
    if (!metrics || (metrics.status !== 'ok' && metrics.status !== 'error')) {
      var status = (metrics && metrics.status) || 'pending';
      var info = metricsStatusText(status, metrics && metrics.error);
      return renderMetricsStatusBlock(status, info.label, info.detail);
    }
    if (typeof metrics.cpuPercent !== 'number' || typeof metrics.memPercent !== 'number') {
      var errorInfo = metricsStatusText('error', metrics.error);
      return renderMetricsStatusBlock('error', errorInfo.label, errorInfo.detail);
    }
    var stale = metrics.status === 'error';
    var cpu = metrics.cpuPercent;
    var mem = metrics.memPercent;
    var cpuLabel = 'CPU 使用率 ' + metricsPercentText(cpu);
    var memLabel = '内存已用 ' + metricsBytesText(metrics.memUsed) + ' / ' + metricsBytesText(metrics.memTotal) + '（' + metricsPercentText(mem) + '）';
    var html = '<div class="metrics-list' + (stale ? ' metrics-stale' : '') + '"' + (stale ? ' title="' + escapeMetricsHTML(metrics.error || '') + '"' : '') + '>';
    html += '<div class="metric-row metric-cpu" role="img" aria-label="' + escapeMetricsHTML(cpuLabel) + '" title="' + escapeMetricsHTML(cpuLabel) + '">' +
      METRICS_ICON_CPU +
      '<span class="metric-bar" aria-hidden="true"><span class="metric-fill metric-' + metricsLevel(cpu) + '" style="width: ' + metricsPercentWidth(cpu) + '%"></span></span>' +
      '<span class="metric-meta"><span class="metric-value">' + escapeMetricsHTML(metricsPercentText(cpu)) + '</span></span></div>';
    html += '<div class="metric-row metric-mem" role="img" aria-label="' + escapeMetricsHTML(memLabel) + '" title="' + escapeMetricsHTML(memLabel) + '">' +
      METRICS_ICON_MEM +
      '<span class="metric-bar" aria-hidden="true"><span class="metric-fill metric-' + metricsLevel(mem) + '" style="width: ' + metricsPercentWidth(mem) + '%"></span></span>' +
      '<span class="metric-meta"><span class="metric-value">' + escapeMetricsHTML(metricsPercentText(mem)) + '</span></span></div>';
    var disks = Array.isArray(metrics.disks) ? metrics.disks : [];
    disks.forEach(function (disk, index) {
      var mount = disk && disk.mount ? String(disk.mount) : '';
      var hasError = Boolean(disk && disk.error);
      var percent = disk ? disk.percent : 0;
      var aria;
      var tooltip;
      var valueText;
      if (hasError) {
        valueText = '—';
        aria = '磁盘 ' + mount + ' 采集失败：' + disk.error;
        tooltip = disk.error;
      } else {
        valueText = metricsPercentText(percent);
        aria = '磁盘 ' + mount + ' 使用率 ' + valueText + '，已用 ' + metricsBytesText(disk.used) + ' / ' + metricsBytesText(disk.total);
        tooltip = aria;
      }
      html += '<div class="metric-row metric-disk' + (hasError ? ' metric-disk-error' : '') + '" role="img" aria-label="' + escapeMetricsHTML(aria) + '" title="' + escapeMetricsHTML(tooltip) + '">' +
        (index === 0 ? METRICS_ICON_DISK : '<span class="metric-icon metric-icon-spacer" aria-hidden="true"></span>') +
        (hasError ? '<span class="metric-bar metric-bar-empty" aria-hidden="true"></span>' : '<span class="metric-bar" aria-hidden="true"><span class="metric-fill metric-' + metricsLevel(percent) + '" style="width: ' + metricsPercentWidth(percent) + '%"></span></span>') +
        '<span class="metric-meta">' +
          '<span class="metric-value">' + escapeMetricsHTML(valueText) + '</span>' +
          '<span class="metric-mount" title="' + escapeMetricsHTML(mount) + '">' + escapeMetricsHTML(mount) + '</span>' +
        '</span></div>';
    });
    if (stale) {
      html += '<div class="metrics-stale-note" title="' + escapeMetricsHTML(metrics.error || '') + '">数据已过期</div>';
    }
    html += '</div>';
    return html;
  }

  // 刷新图标的单圈旋转时长，需与 CSS 中 metrics-refresh-spin 动画时长保持一致。
  var METRICS_SPIN_CYCLE_MS = 900;

  function initResourceMetrics() {
    var table = document.getElementById('server-table');
    if (!table) {
      return;
    }
    var projectID = table.getAttribute('data-metrics-project');
    if (!projectID) {
      return;
    }
    var refreshButtons = [
      document.getElementById('metrics-refresh-button'),
      document.getElementById('mobile-metrics-refresh-button')
    ].filter(function (button) {
      return button !== null;
    });
    var endpoint = '/api/projects/' + encodeURIComponent(projectID) + '/metrics';
    var timer = null;
    var inFlight = false;
    var pendingForce = false;
    var stopped = false;
    var pendingFinish = null;

    var applyMetrics = function (payload) {
      if (!payload || !payload.servers) {
        return;
      }
      table.querySelectorAll('[data-metrics-server]').forEach(function (cell) {
        var serverID = cell.getAttribute('data-metrics-server');
        var item = payload.servers[serverID];
        if (!item) {
          return;
        }
        cell.setAttribute('data-status', item.status || 'pending');
        cell.innerHTML = renderMetricsCell(item);
      });
    };

    var scheduleMetrics = function (seconds) {
      if (timer) {
        clearTimeout(timer);
        timer = null;
      }
      if (stopped || document.visibilityState === 'hidden') {
        return;
      }
      var delaySeconds = Number(seconds);
      if (!isFinite(delaySeconds)) {
        delaySeconds = 15;
      }
      delaySeconds = Math.max(2, Math.min(15, delaySeconds));
      timer = setTimeout(function () {
        fetchMetrics(false);
      }, delaySeconds * 1000);
    };

    var fetchMetrics = function (force) {
      if (stopped) {
        return;
      }
      if (inFlight) {
        if (force) {
          pendingForce = true;
        }
        return;
      }
      if (timer) {
        clearTimeout(timer);
        timer = null;
      }
      inFlight = true;
      refreshButtons.forEach(function (button) {
        button.disabled = true;
        button.classList.add('is-loading');
      });
      var url = endpoint + (force ? '?refresh=1' : '');
      fetch(url, {
        method: 'GET',
        credentials: 'same-origin',
        cache: 'no-store',
        headers: { 'Accept': 'application/json' }
      }).then(function (response) {
        if (response.status === 401) {
          window.location.assign('/login');
          return null;
        }
        if (!response.ok) {
          throw new Error('metrics request failed');
        }
        return response.json();
      }).then(function (payload) {
        if (!payload) {
          return;
        }
        applyMetrics(payload);
        scheduleMetrics(payload.pollAfterSeconds);
      }).catch(function () {
        scheduleMetrics(15);
      }).then(function () {
        var finish = function () {
          inFlight = false;
          refreshButtons.forEach(function (button) {
            button.disabled = false;
            button.classList.remove('is-loading');
          });
          if (pendingForce && !stopped) {
            pendingForce = false;
            fetchMetrics(true);
          }
        };
        var reducedMotion = typeof window.matchMedia === 'function' &&
          window.matchMedia('(prefers-reduced-motion: reduce)').matches;
        if (refreshButtons.length === 0 || reducedMotion) {
          finish();
          return;
        }
        // 等当前这圈动画播放完再恢复按钮，避免箭头停在半圈位置时突然复位。期间保持禁用，避免重复触发。
        pendingFinish = finish;
        // 兜底：动画事件未触发（如页面被切到后台）时，最多再等两圈后强行结束，避免按钮一直禁用。
        setTimeout(function () {
          if (pendingFinish === finish) {
            pendingFinish = null;
            finish();
          }
        }, 2 * METRICS_SPIN_CYCLE_MS);
      });
    };

    refreshButtons.forEach(function (button) {
      var refreshIcon = button.querySelector('svg');
      if (refreshIcon) {
        refreshIcon.addEventListener('animationiteration', function () {
          if (pendingFinish) {
            var finish = pendingFinish;
            pendingFinish = null;
            finish();
          }
        });
      }
      button.addEventListener('click', function () {
        fetchMetrics(true);
      });
    });
    document.addEventListener('visibilitychange', function () {
      if (document.visibilityState === 'hidden') {
        if (timer) {
          clearTimeout(timer);
          timer = null;
        }
        return;
      }
      fetchMetrics(false);
    });
    window.addEventListener('pagehide', function () {
      stopped = true;
      if (timer) {
        clearTimeout(timer);
        timer = null;
      }
    });

    var hasPending = table.querySelector('[data-status="pending"]') !== null;
    scheduleMetrics(hasPending ? 2 : 15);
  }

  // 服务器表单：资源监控开关联动挂载点区域，关闭时隐藏整个挂载点配置。
  function initMonitorForm() {
    var checkbox = document.getElementById('server-monitor-enabled');
    var mounts = document.getElementById('server-disk-mounts');
    if (!checkbox || !mounts) {
      return;
    }
    var mountsField = mounts.closest('.monitor-mounts-field');
    var syncMonitorFields = function () {
      var disabled = !checkbox.checked;
      mounts.readOnly = disabled;
      mounts.classList.toggle('is-disabled', disabled);
      if (mountsField) {
        mountsField.hidden = disabled;
      }
    };
    checkbox.addEventListener('change', syncMonitorFields);
    syncMonitorFields();
  }

  // 服务器分组标题吸顶：与项目页分组标题一致，只让标题里的复选框、胶囊与重命名笔
  // 悬浮置顶（标题行透明、无背景条），条目自然从标题后方穿过，不做裁剪。
  function initServerGroupStickyHeaders() {
    var table = document.getElementById('server-table');
    if (!table) {
      return function () {};
    }
    var groups = Array.prototype.slice.call(table.querySelectorAll('tbody.server-group'));
    if (!groups.length) {
      return function () {};
    }
    var stickyTick = false;
    var update = function () {
      stickyTick = false;
      var line = 0;
      var header = document.querySelector('.app-header');
      if (header) {
        line += header.getBoundingClientRect().height;
      }
      var commandBar = document.getElementById('server-command-bar');
      if (commandBar) {
        line += commandBar.getBoundingClientRect().height;
      }
      var tableHead = table.querySelector('thead');
      if (tableHead) {
        var tableHeadHeight = tableHead.getBoundingClientRect().height;
        if (tableHeadHeight > 0) {
          line += tableHeadHeight;
        }
      }
      // 根据各分组 tbody 的自然位置找出当前应吸顶的分组：tbody 不参与粘附，
      // 不会像粘附中的标题单元格那样始终停在吸顶线，因此能准确判断分组是否已滚过。
      var activeGroup = null;
      groups.forEach(function (group) {
        if (group.hidden) {
          return;
        }
        var headerRow = group.querySelector('tr.server-group-row');
        if (!headerRow || headerRow.hidden) {
          return;
        }
        if (group.getBoundingClientRect().top <= line + 1) {
          activeGroup = group;
        }
      });
      groups.forEach(function (group) {
        var headerRow = group.querySelector('tr.server-group-row');
        if (headerRow) {
          headerRow.classList.toggle('is-stuck', group === activeGroup);
        }
      });
    };
    var schedule = function () {
      if (stickyTick) {
        return;
      }
      stickyTick = true;
      window.requestAnimationFrame(update);
    };
    window.addEventListener('scroll', schedule, { passive: true });
    window.addEventListener('resize', schedule);
    return update;
  }

  function initServerActionLayout() {
    var serverTable = document.getElementById('server-table');
    if (!serverTable) {
      return;
    }
    var actionRows = Array.prototype.slice.call(
      serverTable.querySelectorAll('.server-cell-actions .row-actions')
    );
    if (!actionRows.length) {
      return;
    }
    // 与 CSS 中桌面表格的 12 列网格保持一致：窄桌面每行最多 3 个紧凑按钮，
    // 宽桌面操作列一行最多容纳 4 个常规按钮。
    var totalColumns = 12;
    var compactMaxColumns = 3;
    var wideMaxColumns = 4;
    var desktopQuery = typeof window.matchMedia === 'function'
      ? window.matchMedia('(min-width: 901px)')
      : null;
    var compactDesktopQuery = typeof window.matchMedia === 'function'
      ? window.matchMedia('(min-width: 901px) and (max-width: 1180px)')
      : null;
    var isDesktop = function () {
      if (desktopQuery) {
        return desktopQuery.matches;
      }
      return window.innerWidth >= 901;
    };
    var isCompactDesktop = function () {
      if (compactDesktopQuery) {
        return compactDesktopQuery.matches;
      }
      return window.innerWidth >= 901 && window.innerWidth <= 1180;
    };
    var addMediaListener = function (query, listener) {
      if (!query) {
        return;
      }
      if (typeof query.addEventListener === 'function') {
        query.addEventListener('change', listener);
      } else if (typeof query.addListener === 'function') {
        query.addListener(listener);
      }
    };
    var syncActionLayout = function () {
      var desktop = isDesktop();
      var compact = isCompactDesktop();
      actionRows.forEach(function (row) {
        var items = Array.prototype.filter.call(row.children, function (item) {
          return !item.hidden;
        });
        var itemCount = items.length;
        var maxColumns = compact ? compactMaxColumns : wideMaxColumns;
        // 移动端沿用原有卡片按钮布局。宽桌面只有按钮超过单行容量时才切换为均衡网格。
        if (!desktop || itemCount === 0 || (!compact && itemCount <= maxColumns)) {
          row.classList.remove('is-balanced-grid');
          items.forEach(function (item) {
            item.style.gridColumn = '';
          });
          return;
        }
        row.classList.add('is-balanced-grid');
        // 先按每行最多可容纳数量计算行数，再把按钮尽量平均分到各行，使各行数量相差不超过 1。
        var rowCount = Math.ceil(itemCount / maxColumns);
        var baseCount = Math.floor(itemCount / rowCount);
        var extraRows = itemCount % rowCount;
        var itemIndex = 0;
        for (var rowIndex = 0; rowIndex < rowCount; rowIndex += 1) {
          var columnsInRow = baseCount + (rowIndex < extraRows ? 1 : 0);
          var span = totalColumns / columnsInRow;
          for (var columnIndex = 0; columnIndex < columnsInRow; columnIndex += 1) {
            if (items[itemIndex]) {
              items[itemIndex].style.gridColumn = 'span ' + span;
            }
            itemIndex += 1;
          }
        }
      });
    };
    syncActionLayout();
    window.addEventListener('resize', syncActionLayout);
    window.addEventListener('load', syncActionLayout);
    addMediaListener(desktopQuery, syncActionLayout);
    addMediaListener(compactDesktopQuery, syncActionLayout);
  }

  // 将数值限制在 0~1 之间，用于计算悬浮按钮宽高方向的连续进度。
  function clampUnit(value) {
    return Math.min(1, Math.max(0, value));
  }

  // 根据正文两侧的可用留白计算悬浮按钮与内容右边缘的间距：
  // 最小 24px，随宽屏留白增加最多扩展到 48px，避免 2K 等超宽屏上过于紧贴列表。
  function resolveFloatingStackGap(viewportWidth, pageWidth) {
    var minGap = 24;
    var maxGap = 48;
    var sideSpace = Math.max(0, (viewportWidth - pageWidth) / 2);
    return Math.min(maxGap, minGap + sideSpace * 0.035);
  }

  // 计算悬浮按钮组距视口底部的偏移：
  // 宽高都进入大屏区间后才连续抬高，2K（2560×1440）约 72px，4K（3840×2160）达到 144px 上限。
  // 任一边不足时保持 18px，避免超宽但很矮的窗口或竖屏设备被误判为大屏。
  function resolveFloatingStackBottomOffset(viewportWidth, viewportHeight) {
    var minOffset = 18;
    var maxOffset = 144;
    var widthProgress = clampUnit((viewportWidth - 1440) / (1920 - 1440));
    var heightProgress = clampUnit((viewportHeight - 900) / (2160 - 900));
    var progress = Math.min(widthProgress, heightProgress);
    return minOffset + progress * (maxOffset - minOffset);
  }

  // 右下角悬浮按钮与分组导航：宽屏时贴近居中正文列右侧，大屏时随视口连续抬高，中窄屏保持原有视口边距。
  function initFloatingStackOffset() {
    var page = document.querySelector('.page');
    if (!page || !document.querySelector('.server-fab-stack, .fab-stack')) {
      return;
    }
    var fabSize = 46;
    var minViewportOffset = 18;
    var rootStyle = document.documentElement.style;
    var syncOffset = function () {
      var pageStyle = window.getComputedStyle(page);
      var paddingRight = parseFloat(pageStyle.paddingRight) || 0;
      // 视口宽高使用布局尺寸（不含滚动条），与 fixed 定位基准保持一致。
      var viewportWidth = document.documentElement.clientWidth || window.innerWidth || 0;
      var viewportHeight = document.documentElement.clientHeight || window.innerHeight || 0;
      var pageRect = page.getBoundingClientRect();
      var contentRight = pageRect.right - paddingRight;
      // 按钮组左边缘与正文内容右边缘保持动态间距，避免宽屏下远离内容、超宽屏下又过于紧贴卡片。
      var contentGap = resolveFloatingStackGap(viewportWidth, pageRect.width);
      var offset = viewportWidth - (contentRight + contentGap + fabSize);
      var rightOffset = Math.max(minViewportOffset, Math.round(offset));
      var bottomOffset = Math.round(resolveFloatingStackBottomOffset(viewportWidth, viewportHeight));
      var rightValue = rightOffset + 'px';
      var bottomValue = bottomOffset + 'px';
      var changed = false;
      // 仅在偏移实际变化时写入并通知分组导航重算位置，避免重复触发布局读取。
      if (rootStyle.getPropertyValue('--fab-stack-right-offset') !== rightValue) {
        rootStyle.setProperty('--fab-stack-right-offset', rightValue);
        changed = true;
      }
      if (rootStyle.getPropertyValue('--fab-stack-bottom-offset') !== bottomValue) {
        rootStyle.setProperty('--fab-stack-bottom-offset', bottomValue);
        changed = true;
      }
      if (changed) {
        document.dispatchEvent(new Event('floating-stack-offset-change'));
      }
    };
    syncOffset();
    window.addEventListener('resize', syncOffset);
    window.addEventListener('load', syncOffset);
    // 滚动条出现或消失会改变视口布局宽度，正文列宽度变化时也需要重新对齐。
    if (typeof ResizeObserver === 'function') {
      new ResizeObserver(syncOffset).observe(page);
    }
  }

  // 分组组合框：输入框保持可自由输入，候选面板支持点击与键盘选择。
  function initGroupComboboxes() {
    var comboboxes = Array.prototype.slice.call(document.querySelectorAll('[data-group-combobox]'));
    comboboxes.forEach(function (root) {
      var input = root.querySelector('[data-group-input]');
      var toggle = root.querySelector('[data-group-toggle]');
      var menu = root.querySelector('[data-group-menu]');
      if (!input || !menu) {
        return;
      }
      var options = Array.prototype.slice.call(menu.querySelectorAll('[data-group-option]'));
      if (!options.length) {
        return;
      }
      root.classList.add('has-suggestions');
      if (toggle) {
        toggle.hidden = false;
      }
      var visibleOptions = [];
      var activeIndex = -1;
      var isOpen = false;
      var baseId = input.id || 'group-combobox';
      options.forEach(function (option, index) {
        option.tabIndex = -1;
        if (!option.id) {
          option.id = baseId + '-option-' + index;
        }
        option.setAttribute('aria-selected', 'false');
      });
      var setActive = function (index) {
        activeIndex = index;
        options.forEach(function (option) {
          var active = visibleOptions[index] === option;
          option.classList.toggle('is-active', active);
          option.setAttribute('aria-selected', active ? 'true' : 'false');
        });
        var activeOption = activeIndex >= 0 ? visibleOptions[activeIndex] : null;
        if (activeOption) {
          input.setAttribute('aria-activedescendant', activeOption.id);
          if (typeof activeOption.scrollIntoView === 'function') {
            activeOption.scrollIntoView({ block: 'nearest' });
          }
        } else {
          input.removeAttribute('aria-activedescendant');
        }
      };
      var filterOptions = function (showAll) {
        var keyword = showAll ? '' : input.value.trim().toLowerCase();
        visibleOptions = options.filter(function (option) {
          var text = (option.getAttribute('data-group-option') || option.textContent || '').toLowerCase();
          return keyword === '' || text.indexOf(keyword) !== -1;
        });
        options.forEach(function (option) {
          option.hidden = visibleOptions.indexOf(option) === -1;
        });
        menu.scrollTop = 0;
        setActive(-1);
      };
      var setOpen = function (open) {
        isOpen = open;
        menu.hidden = !open;
        root.classList.toggle('is-open', open);
        input.setAttribute('aria-expanded', open ? 'true' : 'false');
        if (toggle) {
          toggle.setAttribute('aria-expanded', open ? 'true' : 'false');
        }
        if (!open) {
          setActive(-1);
        }
      };
      var openMenu = function (showAll) {
        filterOptions(showAll);
        if (!visibleOptions.length) {
          setOpen(false);
          return;
        }
        setOpen(true);
      };
      var closeMenu = function () {
        if (isOpen) {
          setOpen(false);
        }
      };
      var selectOption = function (option) {
        if (!option) {
          return;
        }
        input.value = option.getAttribute('data-group-option') || option.textContent.trim();
        closeMenu();
        input.focus({ preventScroll: true });
      };
      input.addEventListener('focus', function () {
        openMenu(true);
      });
      input.addEventListener('click', function () {
        if (!isOpen) {
          openMenu(true);
        }
      });
      input.addEventListener('input', function () {
        if (isOpen) {
          filterOptions(false);
          if (!visibleOptions.length) {
            setOpen(false);
          }
        } else {
          openMenu(false);
        }
      });
      input.addEventListener('keydown', function (event) {
        if (event.key === 'ArrowDown') {
          event.preventDefault();
          if (!isOpen) {
            openMenu(true);
            return;
          }
          if (!visibleOptions.length) {
            return;
          }
          var nextIndex = activeIndex + 1;
          if (nextIndex >= visibleOptions.length) {
            nextIndex = 0;
          }
          setActive(nextIndex);
        } else if (event.key === 'ArrowUp') {
          event.preventDefault();
          if (!isOpen) {
            openMenu(true);
            if (!visibleOptions.length) {
              return;
            }
            activeIndex = visibleOptions.length;
          }
          var prevIndex = activeIndex - 1;
          if (prevIndex < 0) {
            prevIndex = visibleOptions.length - 1;
          }
          setActive(prevIndex);
        } else if (event.key === 'Enter') {
          if (isOpen && activeIndex >= 0 && visibleOptions[activeIndex]) {
            event.preventDefault();
            selectOption(visibleOptions[activeIndex]);
          }
        } else if (event.key === 'Escape') {
          if (isOpen) {
            event.preventDefault();
            closeMenu();
          }
        } else if (event.key === 'Tab') {
          closeMenu();
        }
      });
      if (toggle) {
        toggle.addEventListener('mousedown', function (event) {
          event.preventDefault();
        });
        toggle.addEventListener('click', function () {
          var wasOpen = isOpen;
          input.focus({ preventScroll: true });
          if (wasOpen) {
            closeMenu();
          } else {
            openMenu(true);
          }
        });
      }
      menu.addEventListener('mousedown', function (event) {
        event.preventDefault();
      });
      options.forEach(function (option) {
        option.addEventListener('click', function () {
          selectOption(option);
        });
      });
      root.addEventListener('focusout', function (event) {
        if (!root.contains(event.relatedTarget)) {
          closeMenu();
        }
      });
      document.addEventListener('click', function (event) {
        if (!root.contains(event.target)) {
          closeMenu();
        }
      });
    });
  }

  document.addEventListener('DOMContentLoaded', function () {
    initPageToasts();
    initResourceMetrics();
    initMonitorForm();
    initGroupComboboxes();
    initServerActionLayout();
    initFloatingStackOffset();
    syncAppHeaderHeight();
    var appHeader = document.querySelector('.app-header');
    if (appHeader) {
      window.addEventListener('resize', syncAppHeaderHeight);
      window.addEventListener('load', syncAppHeaderHeight);
      if (typeof ResizeObserver === 'function') {
        new ResizeObserver(syncAppHeaderHeight).observe(appHeader);
      }
      if (document.fonts && document.fonts.ready) {
        document.fonts.ready.then(syncAppHeaderHeight);
      }
    }

    // 账号下拉菜单：点击账号按钮展开，点击页面其他位置或按 Esc 收起
    var userDropdown = document.getElementById('user-dropdown');
    if (userDropdown) {
      var userTrigger = userDropdown.querySelector('#user-menu-button');
      var userPanel = userDropdown.querySelector('#user-menu-panel');
      var setMenuOpen = function (open) {
        if (!userPanel || !userTrigger) {
          return;
        }
        userPanel.hidden = !open;
        userTrigger.setAttribute('aria-expanded', open ? 'true' : 'false');
      };
      if (userTrigger) {
        userTrigger.addEventListener('click', function (event) {
          event.stopPropagation();
          setMenuOpen(userPanel.hidden);
        });
      }
      document.addEventListener('click', function (event) {
        if (!userDropdown.contains(event.target)) {
          setMenuOpen(false);
        }
      });
      document.addEventListener('keydown', function (event) {
        if (event.key === 'Escape' && userPanel && !userPanel.hidden) {
          setMenuOpen(false);
          userTrigger.focus();
        }
      });
    }

    // 统一风格的提示模态框（无统一组件时回退到浏览器原生提示）
    var showAlert = function (message) {
      if (window.SSHConsoleModal) {
        window.SSHConsoleModal.alert({ message: message });
      } else {
        window.alert(message);
      }
    };

    // 删除等危险操作前弹出统一风格的确认弹窗
    document.querySelectorAll('form[data-confirm]').forEach(function (form) {
      form.addEventListener('submit', function (event) {
        event.preventDefault();
        var message = form.getAttribute('data-confirm') || '确定要执行此操作吗？';
        var title = form.getAttribute('data-confirm-title') || '确认操作';
        var confirmText = form.getAttribute('data-confirm-ok') || '确定';
        if (!window.SSHConsoleModal) {
          if (window.confirm(message)) {
            form.submit();
          }
          return;
        }
        window.SSHConsoleModal.confirm({
          title: title,
          message: message,
          confirmText: confirmText,
          danger: form.hasAttribute('data-confirm-danger')
        }).then(function (confirmed) {
          if (confirmed) {
            form.submit();
          }
        });
      });
    });

    // 原生 select 渐进增强为统一风格的自定义下拉，原生 select 继续负责表单提交
    var closeAllCustomSelects = function (exceptRoot) {
      document.querySelectorAll('.custom-select.is-open').forEach(function (root) {
        if (root !== exceptRoot && typeof root._closeCustomSelect === 'function') {
          root._closeCustomSelect(false);
        }
      });
    };

    var initCustomSelect = function (select) {
      if (!select || select.getAttribute('data-custom-select-ready') === 'true' || !select.options.length) {
        return;
      }
      select.setAttribute('data-custom-select-ready', 'true');
      select.classList.add('custom-select-native');
      select.tabIndex = -1;
      select.setAttribute('aria-hidden', 'true');

      var wrapper = document.createElement('div');
      wrapper.className = 'custom-select';
      select.parentNode.insertBefore(wrapper, select);
      wrapper.appendChild(select);

      var button = document.createElement('button');
      button.type = 'button';
      button.className = 'custom-select-button';
      if (select.id) {
        button.id = select.id + '-custom-button';
      }
      button.setAttribute('role', 'combobox');
      button.setAttribute('aria-haspopup', 'listbox');
      button.setAttribute('aria-expanded', 'false');

      var valueEl = document.createElement('span');
      valueEl.className = 'custom-select-value';
      button.appendChild(valueEl);
      var arrowEl = document.createElement('span');
      arrowEl.className = 'custom-select-arrow';
      arrowEl.setAttribute('aria-hidden', 'true');
      arrowEl.textContent = '▾';
      button.appendChild(arrowEl);
      wrapper.appendChild(button);

      // 把 label 关联到自定义按钮，点击标签时不再触发隐藏的原生 select
      var label = select.id
        ? document.querySelector('label[for="' + select.id + '"]')
        : null;
      if (label) {
        label.htmlFor = button.id;
      }

      var menu = document.createElement('div');
      menu.className = 'custom-select-menu';
      menu.id = (select.id || 'custom-select') + '-menu';
      menu.setAttribute('role', 'listbox');
      menu.hidden = true;
      if (label) {
        menu.setAttribute('aria-label', label.textContent.replace(/\s+/g, ' ').trim());
      }
      button.setAttribute('aria-controls', menu.id);
      wrapper.appendChild(menu);

      var optionButtons = Array.prototype.slice.call(select.options).map(function (option, index) {
        var item = document.createElement('button');
        item.type = 'button';
        item.className = 'custom-select-option';
        item.id = menu.id + '-option-' + index;
        item.tabIndex = -1;
        item.setAttribute('role', 'option');
        item.setAttribute('data-value', option.value);
        item.disabled = option.disabled;
        var textEl = document.createElement('span');
        textEl.className = 'custom-select-option-text';
        textEl.textContent = option.textContent.trim();
        item.appendChild(textEl);
        var checkEl = document.createElement('span');
        checkEl.className = 'custom-select-check';
        checkEl.setAttribute('aria-hidden', 'true');
        checkEl.textContent = '✓';
        item.appendChild(checkEl);
        menu.appendChild(item);
        return item;
      });

      var activeIndex = -1;
      var isOpen = false;

      var syncDisplay = function () {
        var selected = select.options[select.selectedIndex] || null;
        valueEl.textContent = selected ? selected.textContent.trim() : '';
        optionButtons.forEach(function (item, index) {
          var isSelected = index === select.selectedIndex;
          item.classList.toggle('is-selected', isSelected);
          item.setAttribute('aria-selected', isSelected ? 'true' : 'false');
        });
      };

      var positionMenu = function () {
        var rect = button.getBoundingClientRect();
        var viewportWidth = document.documentElement.clientWidth || window.innerWidth;
        var viewportHeight = window.innerHeight;
        var margin = 8;
        var gap = 4;
        menu.style.minWidth = Math.max(120, Math.round(rect.width)) + 'px';
        menu.style.maxHeight = '260px';
        var menuRect = menu.getBoundingClientRect();
        var left = Math.max(margin, Math.min(rect.left, viewportWidth - margin - menuRect.width));
        menu.style.left = Math.round(left) + 'px';
        var spaceBelow = viewportHeight - rect.bottom - gap - margin;
        var spaceAbove = rect.top - gap - margin;
        var openUp = spaceBelow < menuRect.height && spaceAbove > spaceBelow;
        var availableHeight = openUp ? spaceAbove : spaceBelow;
        menu.style.maxHeight = Math.max(120, Math.min(260, availableHeight)) + 'px';
        if (openUp) {
          menu.style.top = 'auto';
          menu.style.bottom = Math.round(viewportHeight - rect.top + gap) + 'px';
        } else {
          menu.style.bottom = 'auto';
          menu.style.top = Math.round(rect.bottom + gap) + 'px';
        }
      };

      var setActive = function (index) {
        activeIndex = index;
        optionButtons.forEach(function (item, itemIndex) {
          item.classList.toggle('is-active', itemIndex === index);
        });
        var activeItem = index >= 0 ? optionButtons[index] : null;
        if (activeItem) {
          button.setAttribute('aria-activedescendant', activeItem.id);
          if (typeof activeItem.scrollIntoView === 'function') {
            activeItem.scrollIntoView({ block: 'nearest' });
          }
        } else {
          button.removeAttribute('aria-activedescendant');
        }
      };

      var closeMenu = function (focusButton) {
        if (!isOpen) {
          return;
        }
        isOpen = false;
        wrapper.classList.remove('is-open');
        menu.hidden = true;
        button.setAttribute('aria-expanded', 'false');
        setActive(-1);
        if (focusButton) {
          button.focus({ preventScroll: true });
        }
      };

      var openMenu = function () {
        closeAllCustomSelects(wrapper);
        isOpen = true;
        wrapper.classList.add('is-open');
        menu.hidden = false;
        button.setAttribute('aria-expanded', 'true');
        positionMenu();
        setActive(select.selectedIndex);
      };

      var moveActive = function (delta) {
        var count = optionButtons.length;
        if (!count) {
          return;
        }
        var nextIndex = activeIndex < 0
          ? (delta > 0 ? 0 : count - 1)
          : (activeIndex + delta + count) % count;
        setActive(nextIndex);
      };

      var selectOption = function (index) {
        if (index < 0 || index >= select.options.length || select.options[index].disabled) {
          return;
        }
        var changed = select.selectedIndex !== index;
        select.selectedIndex = index;
        syncDisplay();
        if (changed) {
          select.dispatchEvent(new Event('change', { bubbles: true }));
        }
        closeMenu(true);
      };

      wrapper._closeCustomSelect = closeMenu;

      button.addEventListener('click', function () {
        if (isOpen) {
          closeMenu(false);
        } else {
          openMenu();
        }
      });
      button.addEventListener('keydown', function (event) {
        if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
          event.preventDefault();
          if (!isOpen) {
            openMenu();
          }
          moveActive(event.key === 'ArrowDown' ? 1 : -1);
        } else if (event.key === 'Home' && isOpen) {
          event.preventDefault();
          setActive(0);
        } else if (event.key === 'End' && isOpen) {
          event.preventDefault();
          setActive(optionButtons.length - 1);
        } else if (event.key === 'Enter' || event.key === ' ') {
          if (isOpen && activeIndex >= 0) {
            event.preventDefault();
            selectOption(activeIndex);
          }
        } else if (event.key === 'Escape' && isOpen) {
          event.preventDefault();
          closeMenu(true);
        } else if (event.key === 'Tab') {
          closeMenu(false);
        }
      });
      optionButtons.forEach(function (item, index) {
        item.addEventListener('click', function () {
          selectOption(index);
        });
      });
      wrapper.addEventListener('focusout', function (event) {
        if (!wrapper.contains(event.relatedTarget)) {
          closeMenu(false);
        }
      });
      document.addEventListener('click', function (event) {
        if (!wrapper.contains(event.target)) {
          closeMenu(false);
        }
      });
      // 页面或弹窗滚动时关闭固定定位的菜单，避免与触发按钮错位
      document.addEventListener('scroll', function (event) {
        if (isOpen && menu.contains(event.target)) {
          return;
        }
        closeMenu(false);
      }, true);
      window.addEventListener('resize', function () {
        closeMenu(false);
      });

      syncDisplay();
    };

    document.querySelectorAll('select[data-custom-select]').forEach(initCustomSelect);

    // 密码显示与隐藏切换
    document.querySelectorAll('[data-toggle-password]').forEach(function (button) {
      button.addEventListener('click', function () {
        var wrapper = button.closest('.password-wrap');
        if (!wrapper) {
          return;
        }
        var input = wrapper.querySelector('input');
        if (!input) {
          return;
        }
        var show = input.type === 'password';
        input.type = show ? 'text' : 'password';
        button.textContent = show ? '隐藏' : '显示';
        input.focus();
      });
    });

    // 服务器与登录账号表单根据认证方式切换密码与私钥面板
    document.querySelectorAll('form[data-auth-form]').forEach(function (authForm) {
      var panels = authForm.querySelectorAll('[data-auth-panel]');
      var radios = authForm.querySelectorAll('input[name="auth_type"]');
      var syncAuthPanels = function () {
        var selected = authForm.querySelector('input[name="auth_type"]:checked');
        var value = selected ? selected.value : 'password';
        panels.forEach(function (panel) {
          var active = panel.getAttribute('data-auth-panel') === value;
          panel.hidden = !active;
          // 禁用未激活面板内的输入控件，避免隐藏的必填字段阻止浏览器提交表单
          panel.querySelectorAll('input, textarea, select').forEach(function (control) {
            control.disabled = !active;
          });
        });
      };
      radios.forEach(function (radio) {
        radio.addEventListener('change', syncAuthPanels);
      });
      syncAuthPanels();
    });

    // 服务器编辑页：账号新增、编辑、删除与清除指纹改为弹窗内局部提交，不离开当前页面
    var readCSRFToken = function () {
      var serverForm = document.getElementById('server-form');
      var input = serverForm ? serverForm.querySelector('input[name="_csrf"]') : null;
      if (!input) {
        input = document.querySelector('input[name="_csrf"]');
      }
      return input ? input.value : '';
    };
    var confirmModalAction = function (options) {
      if (window.SSHConsoleModal && typeof window.SSHConsoleModal.confirm === 'function') {
        return window.SSHConsoleModal.confirm(options);
      }
      return Promise.resolve(Boolean(window.confirm(options.message || '确定要执行此操作吗？')));
    };
    var postFormAndParseJSON = function (url, params) {
      return fetch(url, {
        method: 'POST',
        credentials: 'same-origin',
        headers: {
          'Accept': 'application/json',
          'Content-Type': 'application/x-www-form-urlencoded; charset=UTF-8'
        },
        body: params
      }).then(function (response) {
        return response.text().then(function (text) {
          var payload = null;
          if (text) {
            try {
              payload = JSON.parse(text);
            } catch (error) {
              payload = null;
            }
          }
          return { response: response, payload: payload };
        });
      });
    };
    var actionErrorMessage = function (result) {
      var payload = result ? result.payload : null;
      if (payload && typeof payload.error === 'string' && payload.error) {
        return payload.error;
      }
      if (!payload) {
        return '操作未完成，登录状态可能已过期或服务暂时不可用，请刷新页面后重试。';
      }
      return '操作失败，请稍后重试。';
    };
    var updateAccountsTable = function (payload) {
      var tbody = document.getElementById('server-accounts-body');
      if (!tbody || !payload) {
        return;
      }
      var selected = tbody.querySelector('input[name="default_account_id"]:checked');
      var selectedId = selected ? selected.value : '';
      if (typeof payload.accounts_html === 'string') {
        tbody.innerHTML = payload.accounts_html;
      }
      var radios = tbody.querySelectorAll('input[name="default_account_id"]');
      var keepRadio = null;
      var fallbackRadio = null;
      Array.prototype.slice.call(radios).forEach(function (radio) {
        if (selectedId && radio.value === selectedId) {
          keepRadio = radio;
        }
        if (payload.default_account_id && radio.value === payload.default_account_id) {
          fallbackRadio = radio;
        }
      });
      var target = keepRadio || fallbackRadio;
      if (target) {
        target.checked = true;
      }
    };

    var accountDialog = document.getElementById('account-dialog');
    var accountForm = document.getElementById('account-form');
    if (accountDialog && accountForm) {
      var accountDialogTitle = document.getElementById('account-dialog-title');
      var accountDialogError = document.getElementById('account-dialog-error');
      var accountAddButton = document.getElementById('account-add-button');
      var accountSubmitButton = document.getElementById('account-dialog-submit');
      var accountsBody = document.getElementById('server-accounts-body');
      var passwordInput = document.getElementById('account-password');
      var passwordRequired = document.getElementById('account-password-required');
      var passwordEditHint = document.getElementById('account-password-edit-hint');
      var privateKeyInput = document.getElementById('account-private-key');
      var privateKeyRequired = document.getElementById('account-private-key-required');
      var privateKeyEditHint = document.getElementById('account-private-key-edit-hint');
      var passphraseHint = document.getElementById('account-passphrase-hint');
      var accountSubmitting = false;

      var setAccountDialogError = function (message) {
        if (!accountDialogError) {
          return;
        }
        accountDialogError.textContent = message || '';
        accountDialogError.hidden = !message;
      };
      var resetPasswordVisibility = function () {
        accountForm.querySelectorAll('[data-toggle-password]').forEach(function (button) {
          var wrapper = button.closest('.password-wrap');
          var input = wrapper ? wrapper.querySelector('input') : null;
          if (input) {
            input.type = 'password';
          }
          button.textContent = '显示';
        });
      };
      var setAuthType = function (value) {
        var targetValue = value === 'key' ? 'key' : 'password';
        var radios = accountForm.querySelectorAll('input[name="auth_type"]');
        radios.forEach(function (radio) {
          radio.checked = radio.value === targetValue;
          if (radio.checked) {
            radio.dispatchEvent(new Event('change', { bubbles: true }));
          }
        });
      };
      var openCreateAccountDialog = function () {
        if (typeof accountDialog.showModal !== 'function') {
          return;
        }
        accountForm.reset();
        resetPasswordVisibility();
        accountForm.setAttribute('action', accountDialog.getAttribute('data-account-create-action') || '');
        accountForm.setAttribute('data-account-mode', 'create');
        accountForm.removeAttribute('data-account-id');
        if (accountDialogTitle) {
          accountDialogTitle.textContent = '新增登录账号';
        }
        if (passwordRequired) {
          passwordRequired.hidden = false;
        }
        if (passwordEditHint) {
          passwordEditHint.hidden = true;
        }
        if (privateKeyRequired) {
          privateKeyRequired.hidden = false;
        }
        if (privateKeyEditHint) {
          privateKeyEditHint.hidden = true;
        }
        if (passwordInput) {
          passwordInput.required = true;
          passwordInput.placeholder = '请输入 SSH 登录密码';
        }
        if (privateKeyInput) {
          privateKeyInput.required = true;
          privateKeyInput.placeholder = '-----BEGIN OPENSSH PRIVATE KEY-----\n...\n-----END OPENSSH PRIVATE KEY-----';
        }
        if (passphraseHint) {
          passphraseHint.textContent = '私钥未加密时留空';
        }
        if (accountSubmitButton) {
          accountSubmitButton.disabled = false;
          accountSubmitButton.textContent = '保存账号';
        }
        setAccountDialogError('');
        setAuthType('password');
        accountDialog.showModal();
      };
      var openEditAccountDialog = function (button) {
        if (typeof accountDialog.showModal !== 'function') {
          return;
        }
        var accountId = button.getAttribute('data-account-edit') || '';
        var username = button.getAttribute('data-account-username') || '';
        var authType = button.getAttribute('data-account-auth-type') || 'password';
        var description = button.getAttribute('data-account-description') || '';
        var actionTemplate = accountDialog.getAttribute('data-account-update-action-template') || '';
        accountForm.reset();
        resetPasswordVisibility();
        accountForm.setAttribute('action', actionTemplate.replace('__ACCOUNT_ID__', encodeURIComponent(accountId)));
        accountForm.setAttribute('data-account-mode', 'edit');
        accountForm.setAttribute('data-account-id', accountId);
        if (accountDialogTitle) {
          accountDialogTitle.textContent = '编辑登录账号';
        }
        var usernameInput = accountForm.querySelector('input[name="username"]');
        if (usernameInput) {
          usernameInput.value = username;
        }
        var descriptionInput = accountForm.querySelector('input[name="description"]');
        if (descriptionInput) {
          descriptionInput.value = description;
        }
        if (passwordRequired) {
          passwordRequired.hidden = true;
        }
        if (passwordEditHint) {
          passwordEditHint.hidden = false;
        }
        if (privateKeyRequired) {
          privateKeyRequired.hidden = true;
        }
        if (privateKeyEditHint) {
          privateKeyEditHint.hidden = false;
        }
        if (passwordInput) {
          passwordInput.required = false;
          passwordInput.value = '';
          passwordInput.placeholder = '请输入新密码';
        }
        if (privateKeyInput) {
          privateKeyInput.required = false;
          privateKeyInput.value = '';
          privateKeyInput.placeholder = '粘贴新私钥';
        }
        var passphraseInput = accountForm.querySelector('input[name="passphrase"]');
        if (passphraseInput) {
          passphraseInput.value = '';
        }
        if (passphraseHint) {
          passphraseHint.textContent = '留空不修改';
        }
        if (accountSubmitButton) {
          accountSubmitButton.disabled = false;
          accountSubmitButton.textContent = '保存修改';
        }
        setAccountDialogError('');
        setAuthType(authType);
        accountDialog.showModal();
      };
      var handleDeleteAccount = function (button) {
        var accountId = button.getAttribute('data-account-delete') || '';
        var username = button.getAttribute('data-account-username') || '';
        var actionTemplate = accountDialog.getAttribute('data-account-delete-action-template') || '';
        if (!accountId || !actionTemplate) {
          return;
        }
        confirmModalAction({
          title: '删除登录账号',
          message: '删除登录账号“' + username + '”？此操作不可恢复。',
          confirmText: '删除',
          danger: true
        }).then(function (confirmed) {
          if (!confirmed) {
            return;
          }
          var params = new URLSearchParams();
          params.set('_csrf', readCSRFToken());
          button.disabled = true;
          postFormAndParseJSON(actionTemplate.replace('__ACCOUNT_ID__', encodeURIComponent(accountId)), params).then(function (result) {
            var payload = result.payload;
            if (result.response.ok && payload && payload.ok === true) {
              updateAccountsTable(payload);
              showPageToast(payload.message || '登录账号已删除', 'success');
              return;
            }
            showPageToast(actionErrorMessage(result), 'error');
          }).catch(function () {
            showPageToast('网络请求失败，请检查网络后重试。', 'error');
          }).then(function () {
            button.disabled = false;
          });
        });
      };

      if (accountAddButton) {
        accountAddButton.addEventListener('click', openCreateAccountDialog);
      }
      if (accountsBody) {
        accountsBody.addEventListener('click', function (event) {
          var target = event.target;
          if (!target || !target.closest) {
            return;
          }
          var editButton = target.closest('button[data-account-edit]');
          if (editButton && accountsBody.contains(editButton)) {
            openEditAccountDialog(editButton);
            return;
          }
          var deleteButton = target.closest('button[data-account-delete]');
          if (deleteButton && accountsBody.contains(deleteButton)) {
            handleDeleteAccount(deleteButton);
          }
        });
      }
      accountForm.addEventListener('submit', function (event) {
        event.preventDefault();
        if (accountSubmitting) {
          return;
        }
        accountSubmitting = true;
        setAccountDialogError('');
        if (accountSubmitButton) {
          accountSubmitButton.disabled = true;
        }
        var params = new URLSearchParams(new FormData(accountForm));
        postFormAndParseJSON(accountForm.getAttribute('action') || accountForm.action, params).then(function (result) {
          var payload = result.payload;
          if (result.response.ok && payload && payload.ok === true) {
            accountDialog.close();
            updateAccountsTable(payload);
            showPageToast(payload.message || '登录账号已保存', 'success');
            return;
          }
          if (payload && typeof payload.error === 'string' && payload.error) {
            setAccountDialogError(payload.error);
            return;
          }
          if (!payload) {
            setAccountDialogError('操作未完成，登录状态可能已过期或服务暂时不可用，请刷新页面后重试。');
            return;
          }
          setAccountDialogError('操作失败，请稍后重试。');
        }).catch(function () {
          setAccountDialogError('网络请求失败，请检查网络后重试。');
        }).then(function () {
          accountSubmitting = false;
          if (accountSubmitButton) {
            accountSubmitButton.disabled = false;
          }
        });
      });
    }

    var hostkeyForm = document.getElementById('server-hostkey-reset-form');
    if (hostkeyForm) {
      var hostkeySubmitting = false;
      hostkeyForm.addEventListener('submit', function (event) {
        event.preventDefault();
        if (hostkeySubmitting) {
          return;
        }
        confirmModalAction({
          title: '重置主机密钥指纹',
          message: '清除已信任的主机密钥指纹？下次连接将重新信任。',
          confirmText: '清除指纹',
          danger: true
        }).then(function (confirmed) {
          if (!confirmed || hostkeySubmitting) {
            return;
          }
          hostkeySubmitting = true;
          var submitButton = hostkeyForm.querySelector('button[type="submit"]');
          if (submitButton) {
            submitButton.disabled = true;
          }
          var params = new URLSearchParams(new FormData(hostkeyForm));
          postFormAndParseJSON(hostkeyForm.getAttribute('action') || hostkeyForm.action, params).then(function (result) {
            var payload = result.payload;
            if (result.response.ok && payload && payload.ok === true) {
              if (payload.has_fingerprint === false) {
                var section = document.getElementById('server-hostkey-section');
                if (section) {
                  section.hidden = true;
                }
              }
              showPageToast(payload.message || '已清除主机密钥指纹', 'success');
              return;
            }
            showPageToast(actionErrorMessage(result), 'error');
          }).catch(function () {
            showPageToast('网络请求失败，请检查网络后重试。', 'error');
          }).then(function () {
            hostkeySubmitting = false;
            if (submitButton) {
              submitButton.disabled = false;
            }
          });
        });
      });
    }

    // 服务器批量选择：支持多选、全选当前搜索结果并按配置限制最大终端数
    var batchButton = document.getElementById('batch-open-button');
    var selectAllCheckbox = document.getElementById('server-select-all');
    var mobileSelectAllCheckbox = document.getElementById('server-select-all-mobile');
    var serverSearchInput = document.getElementById('server-search');
    var selectionCount = document.getElementById('server-selection-count');
    var serverCheckboxes = Array.prototype.slice.call(document.querySelectorAll('#server-table .server-select'));
    var groupCheckboxes = Array.prototype.slice.call(document.querySelectorAll('#server-table .server-group-select'));
    var maxBatchTabs = batchButton ? parseInt(batchButton.getAttribute('data-max-tabs') || '', 10) : 0;
    if (!maxBatchTabs || maxBatchTabs < 1) {
      maxBatchTabs = 12;
    }
    var isServerRowVisible = function (checkbox) {
      var row = checkbox.closest('tr.server-row');
      return Boolean(row && !row.hidden);
    };
    var batchExportButton = document.getElementById('batch-export-button');
    var updateBatchSelection = function () {
      var checkedCount = serverCheckboxes.filter(function (checkbox) {
        return checkbox.checked;
      }).length;
      serverCheckboxes.forEach(function (checkbox) {
        checkbox.disabled = false;
      });
      var visibleCheckboxes = serverCheckboxes.filter(isServerRowVisible);
      var visibleChecked = visibleCheckboxes.filter(function (checkbox) {
        return checkbox.checked;
      }).length;
      var keyword = serverSearchInput ? serverSearchInput.value.trim() : '';
      if (batchButton) {
        batchButton.disabled = checkedCount === 0;
        batchButton.textContent = '批量连接';
      }
      if (batchExportButton) {
        batchExportButton.disabled = checkedCount === 0;
        batchExportButton.textContent = '批量导出';
      }
      if (selectionCount) {
        selectionCount.textContent = '已选 ' + checkedCount + ' / ' + serverCheckboxes.length
          + (keyword ? ' · 显示 ' + visibleCheckboxes.length : '');
        selectionCount.classList.toggle('has-selection', checkedCount > 0);
        selectionCount.title = '已选 ' + checkedCount + ' 台，共 ' + serverCheckboxes.length + ' 台服务器'
          + (keyword ? '，当前搜索显示 ' + visibleCheckboxes.length + ' 台' : '');
      }
      [selectAllCheckbox, mobileSelectAllCheckbox].forEach(function (checkbox) {
        if (!checkbox) {
          return;
        }
        checkbox.checked = visibleCheckboxes.length > 0 && visibleChecked === visibleCheckboxes.length;
        checkbox.indeterminate = visibleChecked > 0 && visibleChecked < visibleCheckboxes.length;
        checkbox.disabled = visibleCheckboxes.length === 0;
      });
      // 同步每个分组标题上的选择框状态，仅统计当前搜索可见的服务器。
      groupCheckboxes.forEach(function (groupCheckbox) {
        var group = groupCheckbox.closest('tbody.server-group');
        if (!group) {
          return;
        }
        var groupVisible = Array.prototype.slice.call(group.querySelectorAll('.server-select')).filter(isServerRowVisible);
        var groupChecked = groupVisible.filter(function (checkbox) {
          return checkbox.checked;
        }).length;
        groupCheckbox.checked = groupVisible.length > 0 && groupChecked === groupVisible.length;
        groupCheckbox.indeterminate = groupChecked > 0 && groupChecked < groupVisible.length;
        groupCheckbox.disabled = groupVisible.length === 0;
      });
    };
    var uncheckHiddenServers = function () {
      serverCheckboxes.forEach(function (checkbox) {
        if (checkbox.checked && !isServerRowVisible(checkbox)) {
          checkbox.checked = false;
        }
      });
    };
    serverCheckboxes.forEach(function (checkbox) {
      checkbox.addEventListener('change', function () {
        updateBatchSelection();
      });
    });
    var toggleVisibleServers = function (sourceCheckbox) {
      var visibleCheckboxes = serverCheckboxes.filter(isServerRowVisible);
      visibleCheckboxes.forEach(function (checkbox) {
        checkbox.checked = sourceCheckbox.checked;
      });
      updateBatchSelection();
    };
    if (selectAllCheckbox) {
      selectAllCheckbox.addEventListener('change', function () {
        toggleVisibleServers(selectAllCheckbox);
      });
    }
    if (mobileSelectAllCheckbox) {
      mobileSelectAllCheckbox.addEventListener('change', function () {
        toggleVisibleServers(mobileSelectAllCheckbox);
      });
    }
    groupCheckboxes.forEach(function (groupCheckbox) {
      groupCheckbox.addEventListener('change', function () {
        var group = groupCheckbox.closest('tbody.server-group');
        if (!group) {
          return;
        }
        Array.prototype.slice.call(group.querySelectorAll('.server-select')).filter(isServerRowVisible).forEach(function (checkbox) {
          checkbox.checked = groupCheckbox.checked;
        });
        updateBatchSelection();
      });
    });
    // 读取服务器行内的账号模板，供批量连接与单服务器连接共用
    var readServerAccountOptions = function (row) {
      var optionsTemplate = row ? row.querySelector('template.server-account-options') : null;
      if (!optionsTemplate || !optionsTemplate.content) {
        return [];
      }
      return Array.prototype.slice.call(optionsTemplate.content.querySelectorAll('option')).map(function (option) {
        return {
          id: option.value,
          username: option.getAttribute('data-username') || option.textContent.trim(),
          description: option.getAttribute('data-description') || '',
          isDefault: option.getAttribute('data-default') === 'true'
        };
      });
    };

    var closeAllAccountPickers = function () {
      document.querySelectorAll('.account-picker.is-open').forEach(function (picker) {
        picker.classList.remove('is-open');
        var toggle = picker.querySelector('.account-picker-button');
        var menu = picker.querySelector('.account-picker-menu');
        if (toggle) {
          toggle.setAttribute('aria-expanded', 'false');
        }
        if (menu) {
          menu.hidden = true;
        }
      });
    };

    // 构建与全站表单风格一致的自定义账号下拉选择器
    var createAccountPicker = function (serverId, serverName, accounts, defaultAccountId) {
      var picker = document.createElement('div');
      picker.className = 'account-picker';
      picker.setAttribute('data-server-id', serverId);
      picker.setAttribute('data-server-name', serverName);
      var selected = null;
      for (var i = 0; i < accounts.length; i++) {
        if (accounts[i].id === defaultAccountId) {
          selected = accounts[i];
          break;
        }
      }
      if (!selected && accounts.length) {
        selected = accounts[0];
      }
      picker.setAttribute('data-value', selected ? selected.id : '');

      var toggle = document.createElement('button');
      toggle.type = 'button';
      toggle.className = 'account-picker-button';
      toggle.setAttribute('aria-haspopup', 'listbox');
      toggle.setAttribute('aria-expanded', 'false');
      var valueEl = document.createElement('span');
      valueEl.className = 'account-picker-value';
      var arrowEl = document.createElement('span');
      arrowEl.className = 'account-picker-arrow';
      arrowEl.setAttribute('aria-hidden', 'true');
      arrowEl.textContent = '▾';
      toggle.appendChild(valueEl);
      toggle.appendChild(arrowEl);

      var menu = document.createElement('div');
      menu.className = 'account-picker-menu';
      menu.setAttribute('role', 'listbox');
      menu.hidden = true;

      var updatePickerDisplay = function () {
        var currentId = picker.getAttribute('data-value') || '';
        var current = null;
        for (var j = 0; j < accounts.length; j++) {
          if (accounts[j].id === currentId) {
            current = accounts[j];
            break;
          }
        }
        valueEl.textContent = current ? current.username + (current.isDefault ? ' · 默认' : '') : '请选择账号';
        toggle.title = current ? current.username + (current.description ? ' · ' + current.description : '') : '';
      };

      // 菜单脱离弹窗滚动区域，按触发按钮位置定位并在视口内展开
      var positionMenu = function () {
        var toggleRect = toggle.getBoundingClientRect();
        var viewportWidth = document.documentElement.clientWidth || window.innerWidth;
        var viewportHeight = window.innerHeight;
        var margin = 8;
        var gap = 4;
        menu.style.minWidth = Math.round(toggleRect.width) + 'px';
        menu.style.maxHeight = '220px';
        var menuRect = menu.getBoundingClientRect();
        var left = toggleRect.right - menuRect.width;
        var maxLeft = Math.max(margin, viewportWidth - margin - menuRect.width);
        if (left < margin) {
          left = margin;
        }
        if (left > maxLeft) {
          left = maxLeft;
        }
        menu.style.left = Math.round(left) + 'px';
        menu.style.right = 'auto';
        var spaceBelow = viewportHeight - toggleRect.bottom - gap - margin;
        var spaceAbove = toggleRect.top - gap - margin;
        var openUp = spaceBelow < menuRect.height && spaceAbove > spaceBelow;
        var availableHeight = openUp ? spaceAbove : spaceBelow;
        menu.style.maxHeight = Math.max(80, Math.min(220, availableHeight)) + 'px';
        if (openUp) {
          menu.style.top = 'auto';
          menu.style.bottom = Math.round(viewportHeight - toggleRect.top + gap) + 'px';
        } else {
          menu.style.bottom = 'auto';
          menu.style.top = Math.round(toggleRect.bottom + gap) + 'px';
        }
      };

      accounts.forEach(function (account) {
        var optionButton = document.createElement('button');
        optionButton.type = 'button';
        optionButton.className = 'account-picker-option';
        optionButton.setAttribute('role', 'option');
        optionButton.setAttribute('data-value', account.id);
        if (selected && selected.id === account.id) {
          optionButton.classList.add('is-selected');
          optionButton.setAttribute('aria-selected', 'true');
        } else {
          optionButton.setAttribute('aria-selected', 'false');
        }
        var mainEl = document.createElement('span');
        mainEl.className = 'account-picker-option-main';
        var nameEl = document.createElement('span');
        nameEl.className = 'account-picker-option-name';
        var usernameEl = document.createElement('span');
        usernameEl.className = 'account-picker-option-username';
        usernameEl.textContent = account.username;
        nameEl.appendChild(usernameEl);
        if (account.isDefault) {
          var defaultBadge = document.createElement('span');
          defaultBadge.className = 'account-default-badge';
          defaultBadge.textContent = '默认';
          nameEl.appendChild(defaultBadge);
        }
        mainEl.appendChild(nameEl);
        if (account.description) {
          var descEl = document.createElement('span');
          descEl.className = 'account-picker-option-desc';
          descEl.textContent = account.description;
          mainEl.appendChild(descEl);
        }
        var checkEl = document.createElement('span');
        checkEl.className = 'account-picker-check';
        checkEl.setAttribute('aria-hidden', 'true');
        checkEl.textContent = '✓';
        optionButton.appendChild(mainEl);
        optionButton.appendChild(checkEl);
        optionButton.addEventListener('click', function (event) {
          event.stopPropagation();
          picker.setAttribute('data-value', account.id);
          menu.querySelectorAll('.account-picker-option').forEach(function (item) {
            var active = item === optionButton;
            item.classList.toggle('is-selected', active);
            item.setAttribute('aria-selected', active ? 'true' : 'false');
          });
          updatePickerDisplay();
          closeAllAccountPickers();
        });
        menu.appendChild(optionButton);
      });

      toggle.addEventListener('click', function (event) {
        event.stopPropagation();
        var willOpen = menu.hidden;
        closeAllAccountPickers();
        if (!willOpen) {
          return;
        }
        menu.hidden = false;
        picker.classList.add('is-open');
        toggle.setAttribute('aria-expanded', 'true');
        positionMenu();
      });

      updatePickerDisplay();
      picker.appendChild(toggle);
      picker.appendChild(menu);
      return picker;
    };

    document.addEventListener('click', function () {
      closeAllAccountPickers();
    });
    document.addEventListener('keydown', function (event) {
      if (event.key === 'Escape' && document.querySelector('.account-picker.is-open')) {
        event.preventDefault();
        closeAllAccountPickers();
      }
    });
    // 弹窗或页面滚动时关闭固定定位的菜单，避免菜单与触发按钮错位
    document.addEventListener('scroll', function (event) {
      var target = event.target;
      if (target && target.classList && target.classList.contains('account-picker-menu')) {
        return;
      }
      if (document.querySelector('.account-picker.is-open')) {
        closeAllAccountPickers();
      }
    }, true);
    window.addEventListener('resize', closeAllAccountPickers);

    // 批量连接前先统一选择每台服务器的登录账号
    var batchDialog = document.getElementById('batch-account-dialog');
    var batchAccountForm = document.getElementById('batch-account-form');
    var batchAccountList = document.getElementById('batch-account-list');
    if (batchButton && batchDialog && batchAccountForm && batchAccountList) {
      batchButton.addEventListener('click', function () {
        var checkedBoxes = serverCheckboxes.filter(function (checkbox) {
          return checkbox.checked;
        });
        if (checkedBoxes.length === 0) {
          showAlert('请先勾选服务器。');
          return;
        }
        if (checkedBoxes.length > maxBatchTabs) {
          showAlert('最多同时打开 ' + maxBatchTabs + ' 台终端，请减少选择。');
          return;
        }
        batchAccountList.textContent = '';
        // 清理上一次打开弹窗时生成的隐藏目标参数
        batchAccountForm.querySelectorAll('input[name="target"]').forEach(function (input) {
          input.remove();
        });
        checkedBoxes.forEach(function (checkbox) {
          var row = checkbox.closest('tr.server-row');
          if (!row) {
            return;
          }
          var serverId = checkbox.value;
          var nameEl = row.querySelector('.cell-title');
          var serverName = nameEl ? nameEl.textContent.trim() : serverId;
          var addressEl = row.querySelector('td:nth-child(3) .mono');
          var address = addressEl ? addressEl.textContent.trim() : '';
          var accounts = readServerAccountOptions(row);
          var defaultAccountId = row.getAttribute('data-default-account-id') || '';

          var item = document.createElement('div');
          item.className = 'batch-account-item';
          var info = document.createElement('div');
          info.className = 'batch-account-info';
          var title = document.createElement('div');
          title.className = 'cell-title';
          title.textContent = serverName;
          var desc = document.createElement('div');
          desc.className = 'cell-desc mono';
          desc.textContent = address;
          info.appendChild(title);
          info.appendChild(desc);
          item.appendChild(info);
          item.appendChild(createAccountPicker(serverId, serverName, accounts, defaultAccountId));
          batchAccountList.appendChild(item);
        });
        if (typeof batchDialog.showModal === 'function') {
          batchDialog.showModal();
        }
      });
      batchDialog.addEventListener('close', closeAllAccountPickers);
      batchAccountForm.addEventListener('submit', function () {
        batchAccountForm.querySelectorAll('input[name="target"]').forEach(function (input) {
          input.remove();
        });
        var pickers = batchAccountList.querySelectorAll('.account-picker');
        if (pickers.length === 0) {
          return;
        }
        pickers.forEach(function (picker) {
          var input = document.createElement('input');
          input.type = 'hidden';
          input.name = 'target';
          input.value = picker.getAttribute('data-server-id') + ':' + picker.getAttribute('data-value');
          batchAccountForm.appendChild(input);
        });
        closeAllAccountPickers();
        if (batchDialog.open) {
          batchDialog.close();
        }
      });
    }

    // 单个多账号服务器：点击“连接”后用下拉框选择登录账号
    var singleConnectDialog = document.getElementById('single-connect-dialog');
    var singleConnectForm = document.getElementById('single-connect-form');
    var singleConnectPicker = document.getElementById('single-connect-picker');
    var singleConnectServer = document.getElementById('single-connect-server');
    var singleConnectAccountInput = document.getElementById('single-connect-account-input');
    var serverConnectButtons = Array.prototype.slice.call(document.querySelectorAll('.server-connect-button'));
    if (singleConnectDialog && singleConnectForm && singleConnectPicker && serverConnectButtons.length) {
      var singleConnectBaseUrl = '';
      serverConnectButtons.forEach(function (button) {
        button.addEventListener('click', function () {
          var row = button.closest('tr.server-row');
          var accounts = readServerAccountOptions(row);
          var serverName = button.getAttribute('data-server-name') || '';
          var serverCheckbox = row ? row.querySelector('.server-select') : null;
          var serverId = serverCheckbox ? serverCheckbox.value : '';
          var defaultAccountId = row ? row.getAttribute('data-default-account-id') || '' : '';
          singleConnectBaseUrl = button.getAttribute('data-terminal-base') || '';
          singleConnectPicker.textContent = '';
          if (singleConnectServer) {
            singleConnectServer.textContent = serverName;
          }
          singleConnectPicker.appendChild(createAccountPicker(serverId, serverName, accounts, defaultAccountId));
          if (typeof singleConnectDialog.showModal === 'function') {
            singleConnectDialog.showModal();
          }
        });
      });
      singleConnectForm.addEventListener('submit', function (event) {
        var picker = singleConnectPicker.querySelector('.account-picker');
        var accountId = picker ? picker.getAttribute('data-value') || '' : '';
        if (!singleConnectBaseUrl || !accountId) {
          event.preventDefault();
          showAlert('请选择登录账号。');
          return;
        }
        singleConnectForm.action = singleConnectBaseUrl;
        if (singleConnectAccountInput) {
          singleConnectAccountInput.value = accountId;
        }
        closeAllAccountPickers();
        if (singleConnectDialog.open) {
          singleConnectDialog.close();
        }
      });
      singleConnectDialog.addEventListener('close', closeAllAccountPickers);
    }

    // 批量导出服务器：管理员勾选服务器后选择目标项目并复制配置
    var batchExportDialog = document.getElementById('batch-export-dialog');
    var batchExportForm = document.getElementById('batch-export-form');
    var batchExportCount = document.getElementById('batch-export-count');
    if (batchExportButton && batchExportDialog && batchExportForm) {
      batchExportButton.addEventListener('click', function () {
        var checkedBoxes = serverCheckboxes.filter(function (checkbox) {
          return checkbox.checked;
        });
        if (checkedBoxes.length === 0) {
          showAlert('请先勾选服务器。');
          return;
        }
        batchExportForm.querySelectorAll('input[name="server_ids"]').forEach(function (input) {
          input.remove();
        });
        checkedBoxes.forEach(function (checkbox) {
          var input = document.createElement('input');
          input.type = 'hidden';
          input.name = 'server_ids';
          input.value = checkbox.value;
          batchExportForm.appendChild(input);
        });
        if (batchExportCount) {
          batchExportCount.textContent = String(checkedBoxes.length);
        }
        if (typeof batchExportDialog.showModal === 'function') {
          batchExportDialog.showModal();
        }
      });
      batchExportForm.addEventListener('submit', function () {
        if (batchExportDialog.open) {
          batchExportDialog.close();
        }
      });
    }

    updateBatchSelection();

    // 列表页：顶部命令栏与吸顶表头需要实时同步实际高度，适配顶栏换行、缩放与字体变化。
    var listCommandBar = document.querySelector('.list-command-bar, #server-command-bar');
    if (listCommandBar) {
      var rootElement = document.documentElement;
      var stickyTable = document.querySelector('#server-table, #users-table');
      var stickyTableHead = stickyTable ? stickyTable.querySelector('thead') : null;
      var syncStickyHeights = function () {
        rootElement.style.setProperty('--list-bar-height', listCommandBar.getBoundingClientRect().height + 'px');
        if (stickyTableHead) {
          rootElement.style.setProperty('--list-thead-height', stickyTableHead.getBoundingClientRect().height + 'px');
        }
        // 搜索过滤后部分分组标题可能被隐藏，只取当前可见分组标题的高度。
        var visibleGroupRow = document.querySelector('#server-table tr.server-group-row:not([hidden])');
        if (visibleGroupRow) {
          var groupRowHeight = visibleGroupRow.getBoundingClientRect().height;
          if (groupRowHeight > 0) {
            rootElement.style.setProperty('--server-group-row-height', groupRowHeight + 'px');
          }
        }
        // 项目页吸顶分组标题高度：同样只取当前可见分组标题，供滚动定位与 scroll-padding 使用。
        var visibleProjectGroupHead = document.querySelector('#project-groups .project-group:not([hidden]) .project-group-head');
        if (visibleProjectGroupHead) {
          var projectHeadHeight = visibleProjectGroupHead.getBoundingClientRect().height;
          if (projectHeadHeight > 0) {
            rootElement.style.setProperty('--project-group-head-height', projectHeadHeight + 'px');
          }
        }
      };
      syncStickyHeights();
      window.addEventListener('resize', syncStickyHeights);
      window.addEventListener('load', syncStickyHeights);
      if (typeof ResizeObserver === 'function') {
        var stickyHeightObserver = new ResizeObserver(syncStickyHeights);
        if (appHeader) {
          stickyHeightObserver.observe(appHeader);
        }
        stickyHeightObserver.observe(listCommandBar);
        if (stickyTableHead) {
          stickyHeightObserver.observe(stickyTableHead);
        }
        if (stickyTable) {
          stickyHeightObserver.observe(stickyTable);
        }
      }
      if (document.fonts && document.fonts.ready) {
        document.fonts.ready.then(syncStickyHeights);
      }
    }

    // 右下角回到顶部按钮：仅在页面滚动一定距离后显示，并尊重减少动态效果偏好。
    var backToTopButton = document.getElementById('back-to-top-button');
    if (backToTopButton) {
      var backToTopThreshold = 400;
      var scrollTicking = false;
      var updateBackToTopVisibility = function () {
        var scrollTop = window.pageYOffset || document.documentElement.scrollTop || 0;
        backToTopButton.hidden = scrollTop < backToTopThreshold;
      };
      window.addEventListener('scroll', function () {
        if (scrollTicking) {
          return;
        }
        scrollTicking = true;
        window.requestAnimationFrame(function () {
          scrollTicking = false;
          updateBackToTopVisibility();
        });
      }, { passive: true });
      backToTopButton.addEventListener('click', function () {
        var prefersReducedMotion = window.matchMedia
          && window.matchMedia('(prefers-reduced-motion: reduce)').matches;
        window.scrollTo({ top: 0, behavior: prefersReducedMotion ? 'auto' : 'smooth' });
      });
      updateBackToTopVisibility();
    }

    // 分组导航：服务器列表与项目列表共用同一套右下角悬浮菜单交互。
    // 桌面布局（>900px）默认展开，仅由右下角悬浮按钮切换。
    // 移动端布局（<=900px）默认收起，点击外部区域、分组项或按 Esc 后收起。
    // 全部未分组时由服务端不渲染导航，搜索后没有可见命名分组时隐藏导航。
    var initGroupNav = function (options) {
      var groupNav = document.getElementById(options.navId);
      var groupNavToggle = document.getElementById(options.toggleId);
      if (!groupNav || !groupNavToggle) {
        return function () {};
      }
      var groupElements = Array.prototype.slice.call(document.querySelectorAll(options.groupSelector));
      var groupNavItems = Array.prototype.slice.call(groupNav.querySelectorAll('.server-group-nav-item'));
      var groupNavEntries = groupNavItems.map(function (item) {
        return item.closest('li');
      });
      // 与列表页移动端卡片布局断点保持一致，用于判断分组导航的交互模式。
      var groupNavMobileQuery = typeof window.matchMedia === 'function'
        ? window.matchMedia('(max-width: 900px)')
        : null;
      var isMobileGroupNav = function () {
        return Boolean(groupNavMobileQuery && groupNavMobileQuery.matches);
      };
      // 当前所处的布局模式：跨过断点时重新应用对应模式的默认展开状态，
      // 同一模式内窗口缩放则保留用户通过悬浮按钮切换后的状态。
      var groupNavMobileMode = isMobileGroupNav();
      var groupNavUserToggled = false;
      var groupForNavItem = function (item) {
        var index = parseInt(item.getAttribute('data-group-target') || '', 10);
        if (isNaN(index) || index < 0 || index >= groupElements.length) {
          return null;
        }
        return groupElements[index];
      };
      var groupTargetForNavItem = function (item) {
        var group = groupForNavItem(item);
        if (!group) {
          return null;
        }
        if (options.getTarget) {
          return options.getTarget(group);
        }
        return group;
      };
      var isGroupNavItemVisible = function (item) {
        var group = groupForNavItem(item);
        if (!group) {
          return false;
        }
        if (options.isGroupVisible) {
          return options.isGroupVisible(group);
        }
        return !group.hidden;
      };
      var isNamedGroupNavItem = function (item) {
        return item.getAttribute('data-group-name') !== '未分组';
      };
      var getGroupStickyOffset = function () {
        var header = document.querySelector('.app-header');
        var commandBar = options.commandBarSelector
          ? document.querySelector(options.commandBarSelector)
          : null;
        var table = options.tableSelector
          ? document.querySelector(options.tableSelector)
          : null;
        var tableHead = table ? table.querySelector('thead') : null;
        var offset = 0;
        if (header) {
          offset += header.getBoundingClientRect().height;
        }
        if (commandBar) {
          offset += commandBar.getBoundingClientRect().height;
        }
        if (tableHead) {
          var tableHeadHeight = tableHead.getBoundingClientRect().height;
          if (tableHeadHeight > 0) {
            offset += tableHeadHeight;
          }
        }
        return offset;
      };
      var readSafeAreaInset = function (property, fallback) {
        var rootStyle = window.getComputedStyle(document.documentElement);
        var value = parseFloat(rootStyle.getPropertyValue(property));
        return isNaN(value) ? fallback : value;
      };
      // 计算面板顶部需要避开的实际边界：顶栏、命令栏与表头在滚动到顶部时可能尚未吸顶，
      // 位置比吸顶偏移更靠下，需要按它们当前实际底边计算，避免面板被这些元素盖住。
      var getGroupNavTopBoundary = function () {
        var boundary = getGroupStickyOffset();
        var header = document.querySelector('.app-header');
        if (header) {
          var headerRect = header.getBoundingClientRect();
          if (headerRect.height > 0) {
            boundary = Math.max(boundary, headerRect.bottom);
          }
        }
        var commandBar = options.commandBarSelector
          ? document.querySelector(options.commandBarSelector)
          : null;
        if (commandBar) {
          var barRect = commandBar.getBoundingClientRect();
          if (barRect.height > 0) {
            boundary = Math.max(boundary, barRect.bottom);
          }
        }
        var table = options.tableSelector
          ? document.querySelector(options.tableSelector)
          : null;
        var tableHead = table ? table.querySelector('thead') : null;
        if (tableHead) {
          var headRect = tableHead.getBoundingClientRect();
          if (headRect.height > 0) {
            boundary = Math.max(boundary, headRect.bottom);
          }
        }
        return boundary;
      };
      var positionGroupNav = function () {
        // 按右下角悬浮按钮组的实际高度定位面板，保证“回到顶部”按钮显隐时面板始终只隔一个按钮间距。
        var fabStack = document.querySelector(options.fabStackSelector);
        if (!fabStack) {
          return;
        }
        var stackRect = fabStack.getBoundingClientRect();
        if (stackRect.height <= 0) {
          return;
        }
        var viewportHeight = window.innerHeight || document.documentElement.clientHeight || 0;
        var gap = 10;
        var bottomOffset = viewportHeight - stackRect.top + gap;
        // 面板向上展开时需避开吸顶的顶栏、命令栏与表头，否则小屏分组较多时面板顶部会被它们盖住。
        var topBoundary = getGroupNavTopBoundary() + 8;
        var availableHeight = stackRect.top - gap - topBoundary;
        var maxHeight = Math.max(80, Math.min(viewportHeight * 0.5, availableHeight));
        groupNav.style.setProperty('--server-group-nav-bottom', Math.round(bottomOffset) + 'px');
        groupNav.style.setProperty('--server-group-nav-max-height', Math.round(maxHeight) + 'px');

        // 仅在面板展开且实际可见时测量自适应宽度，隐藏时跳过，避免把 0 当作可用宽度。
        if (!groupNav.classList.contains('is-open') || groupNav.hidden) {
          return;
        }
        var panelWidth = groupNav.getBoundingClientRect().width;
        if (panelWidth <= 0) {
          return;
        }
        var viewportWidth = document.documentElement.clientWidth || window.innerWidth || 0;
        var safeLeft = readSafeAreaInset('--safe-area-left', 18);
        var safeRight = readSafeAreaInset('--safe-area-right', 18);
        // 左侧极限为视口安全边距，右侧极限保证面板不超出视口安全边距。
        var maxLeft = viewportWidth - safeRight - panelWidth;
        if (maxLeft < safeLeft) {
          maxLeft = safeLeft;
        }
        // 宽屏时面板左边缘与按钮组左边缘对齐，落在正文右侧空白区域。
        // 空间不足时改为贴近视口右侧安全边距，随窗口宽度连续滑动。
        // 按钮组已贴视口右侧时，该位置自然与按钮组右边缘对齐。
        var alignedLeft = Math.min(stackRect.left, maxLeft);
        alignedLeft = Math.max(safeLeft, alignedLeft);
        groupNav.style.setProperty('--server-group-nav-left', Math.round(alignedLeft) + 'px');
        groupNav.classList.add('is-horizontally-positioned');
      };
      var setGroupNavOpen = function (open) {
        groupNav.classList.toggle('is-open', open);
        groupNavToggle.setAttribute('aria-expanded', open ? 'true' : 'false');
        if (open) {
          positionGroupNav();
          keepActiveItemVisible(groupNav.querySelector('.server-group-nav-item.is-active'));
          // 同一页面上的悬浮面板互斥：通知其他面板收起，避免同时展开重叠。
          document.dispatchEvent(new CustomEvent('floating-panel-open', { detail: { source: options.navId } }));
        }
      };
      var applyGroupNavDefault = function () {
        if (groupNavUserToggled) {
          return;
        }
        setGroupNavOpen(!isMobileGroupNav());
      };
      document.addEventListener('floating-panel-open', function (event) {
        var source = event.detail && event.detail.source;
        if (!source || source === options.navId) {
          return;
        }
        if (groupNav.classList.contains('is-open')) {
          groupNavUserToggled = true;
          setGroupNavOpen(false);
        }
      });
      // 分组很多时面板内部会出现滚动，把当前高亮分组滚到面板中部，
      // 让悬浮菜单的滚动节奏大致跟随列表分组推进，而不是高亮项一直贴在面板边缘。
      // 只调整面板自身 scrollTop，不滚动页面。
      var keepActiveItemVisible = function (item) {
        if (!item || !groupNav.classList.contains('is-open') || groupNav.hidden) {
          return;
        }
        var navRect = groupNav.getBoundingClientRect();
        var itemRect = item.getBoundingClientRect();
        if (navRect.height <= 0 || itemRect.height <= 0) {
          return;
        }
        var itemCenter = (itemRect.top + itemRect.bottom) / 2;
        var navCenter = (navRect.top + navRect.bottom) / 2;
        var delta = itemCenter - navCenter;
        if (Math.abs(delta) > 1) {
          groupNav.scrollTop += delta;
        }
      };
      var updateActiveGroup = function () {
        var visibleItems = groupNavItems.filter(isGroupNavItemVisible);
        var visibleTargets = visibleItems.map(groupTargetForNavItem);
        if (!visibleTargets.length) {
          return;
        }
        var stickyOffset = getGroupStickyOffset();
        var activeIndex = 0;
        // 高亮只跟随滚到吸顶线以下的分组，末尾滚不到吸顶线的分组不强行跳到最后一个，
        // 避免滚动到底时高亮跳项，点击这些分组仍可正常跳转。
        visibleTargets.forEach(function (target, index) {
          if (target && target.getBoundingClientRect().top <= stickyOffset + 1) {
            activeIndex = index;
          }
        });
        var activeItem = visibleItems[activeIndex];
        var activeChanged = false;
        groupNavItems.forEach(function (item) {
          var active = item === activeItem;
          if (item.classList.contains('is-active') !== active) {
            activeChanged = true;
          }
          item.classList.toggle('is-active', active);
          if (active) {
            item.setAttribute('aria-current', 'true');
          } else {
            item.removeAttribute('aria-current');
          }
        });
        // 仅在高亮分组变化时重算面板滚动位置，避免页面滚动每帧强制回流，
        // 也避免用户手动滚动面板后轻微滚动页面就被立刻拉回高亮项。
        if (activeChanged) {
          keepActiveItemVisible(activeItem);
        }
      };
      var syncGroupNav = function () {
        var visibleNamedCount = 0;
        groupNavItems.forEach(function (item, index) {
          var visible = isGroupNavItemVisible(item);
          if (visible && isNamedGroupNavItem(item)) {
            visibleNamedCount += 1;
          }
          if (groupNavEntries[index]) {
            groupNavEntries[index].hidden = !visible;
          }
        });
        // 只要还有可见的命名分组就保留导航，搜索后只剩未分组或没有结果时暂时隐藏。
        var shouldShow = visibleNamedCount > 0;
        groupNav.hidden = !shouldShow;
        groupNavToggle.hidden = !shouldShow;
        // 先按当前可见项更新面板尺寸与位置，再同步高亮并居中。
        positionGroupNav();
        updateActiveGroup();
      };
      var scrollToGroup = function (item) {
        var target = groupTargetForNavItem(item);
        if (!target) {
          return;
        }
        var currentScrollTop = window.pageYOffset || document.documentElement.scrollTop || 0;
        var targetTop = target.getBoundingClientRect().top + currentScrollTop - getGroupStickyOffset();
        var prefersReducedMotion = window.matchMedia
          && window.matchMedia('(prefers-reduced-motion: reduce)').matches;
        window.scrollTo({ top: Math.max(0, targetTop), behavior: prefersReducedMotion ? 'auto' : 'smooth' });
        // 桌面布局定位后保持展开。移动端定位后收起并把焦点交还悬浮按钮。
        if (isMobileGroupNav()) {
          setGroupNavOpen(false);
          groupNavToggle.focus();
        }
        updateActiveGroup();
      };
      groupNavItems.forEach(function (item) {
        item.addEventListener('click', function () {
          scrollToGroup(item);
        });
      });
      groupNavToggle.addEventListener('click', function (event) {
        event.stopPropagation();
        var willOpen = !groupNav.classList.contains('is-open');
        groupNavUserToggled = true;
        setGroupNavOpen(willOpen);
        if (willOpen) {
          updateActiveGroup();
        }
      });
      document.addEventListener('click', function (event) {
        // 仅移动端布局支持点击外部收起。桌面布局只能由悬浮按钮切换。
        if (!isMobileGroupNav() || !groupNav.classList.contains('is-open')) {
          return;
        }
        if (groupNav.contains(event.target) || groupNavToggle.contains(event.target)) {
          return;
        }
        groupNavUserToggled = true;
        setGroupNavOpen(false);
      });
      document.addEventListener('keydown', function (event) {
        // 桌面布局要求只有悬浮按钮能收起面板，Escape 关闭仅保留在移动端。
        if (!isMobileGroupNav() || event.key !== 'Escape' || !groupNav.classList.contains('is-open')) {
          return;
        }
        groupNavUserToggled = true;
        setGroupNavOpen(false);
        groupNavToggle.focus();
      });
      var syncGroupNavScrollTick = false;
      window.addEventListener('scroll', function () {
        if (syncGroupNavScrollTick) {
          return;
        }
        syncGroupNavScrollTick = true;
        window.requestAnimationFrame(function () {
          syncGroupNavScrollTick = false;
          // 先更新面板位置与可用高度，再按新尺寸计算高亮并居中。
          positionGroupNav();
          updateActiveGroup();
        });
      }, { passive: true });
      var handleGroupNavResize = function () {
        var nowMobile = isMobileGroupNav();
        if (nowMobile !== groupNavMobileMode) {
          // 跨过布局断点时重新应用新模式的默认状态。
          groupNavMobileMode = nowMobile;
          groupNavUserToggled = false;
        }
        applyGroupNavDefault();
        syncGroupNav();
        keepActiveItemVisible(groupNav.querySelector('.server-group-nav-item.is-active'));
      };
      window.addEventListener('resize', handleGroupNavResize);
      // 悬浮按钮横纵偏移变化后立即重算面板位置，避免按钮已经移动而面板仍停在原处。
      document.addEventListener('floating-stack-offset-change', positionGroupNav);
      if (groupNavMobileQuery) {
        if (typeof groupNavMobileQuery.addEventListener === 'function') {
          groupNavMobileQuery.addEventListener('change', handleGroupNavResize);
        } else if (typeof groupNavMobileQuery.addListener === 'function') {
          groupNavMobileQuery.addListener(handleGroupNavResize);
        }
      }
      // 悬浮按钮组高度可能因“回到顶部”按钮显隐而变化，分组过滤或字体加载也可能改变面板自适应宽度，
      // 监听两者尺寸变化，保证面板紧跟按钮组并同步重算横向位置。
      if (typeof ResizeObserver === 'function') {
        var groupNavStack = document.querySelector(options.fabStackSelector);
        var groupNavPositionObserver = new ResizeObserver(function () {
          positionGroupNav();
          keepActiveItemVisible(groupNav.querySelector('.server-group-nav-item.is-active'));
        });
        if (groupNavStack) {
          groupNavPositionObserver.observe(groupNavStack);
        }
        groupNavPositionObserver.observe(groupNav);
      }
      applyGroupNavDefault();
      syncGroupNav();
      positionGroupNav();
      return syncGroupNav;
    };

    var syncServerGroupNav = initGroupNav({
      navId: 'server-group-nav',
      toggleId: 'server-group-nav-toggle',
      groupSelector: '#server-table tbody.server-group',
      fabStackSelector: '.server-fab-stack',
      commandBarSelector: '#server-command-bar',
      tableSelector: '#server-table',
      isGroupVisible: function (group) {
        var header = group.querySelector('tr.server-group-row');
        return Boolean(header && !header.hidden);
      },
      getTarget: function (group) {
        return group.querySelector('tr.server-group-row');
      }
    });

    var syncProjectGroupNav = initGroupNav({
      navId: 'project-group-nav',
      toggleId: 'project-group-nav-toggle',
      groupSelector: '#project-groups .project-group',
      fabStackSelector: '.fab-stack',
      commandBarSelector: '#project-command-bar'
    });

    // 项目新增悬浮按钮：点击展开“新增项目/导入项目”菜单，并与分组导航面板互斥。
    var initProjectAddMenu = function () {
      var addWrap = document.querySelector('[data-project-add]');
      if (!addWrap) {
        return;
      }
      var addButton = document.getElementById('project-add-button');
      var addMenu = document.getElementById('project-add-menu');
      if (!addButton || !addMenu) {
        return;
      }
      var addItems = Array.prototype.slice.call(addMenu.querySelectorAll('[role="menuitem"]'));
      var addMenuOpen = false;
      var closeAddMenu = function (restoreFocus) {
        if (!addMenuOpen) {
          return;
        }
        addMenuOpen = false;
        addMenu.hidden = true;
        addWrap.classList.remove('is-open');
        addButton.setAttribute('aria-expanded', 'false');
        if (restoreFocus) {
          addButton.focus({ preventScroll: true });
        }
      };
      var openAddMenu = function () {
        addMenuOpen = true;
        addMenu.hidden = false;
        addWrap.classList.add('is-open');
        addButton.setAttribute('aria-expanded', 'true');
        document.dispatchEvent(new CustomEvent('floating-panel-open', { detail: { source: 'project-add-menu' } }));
        if (addItems.length) {
          addItems[0].focus({ preventScroll: true });
        }
      };
      addButton.addEventListener('click', function (event) {
        event.stopPropagation();
        if (addMenuOpen) {
          closeAddMenu(false);
        } else {
          openAddMenu();
        }
      });
      addItems.forEach(function (item) {
        item.addEventListener('click', function () {
          closeAddMenu(false);
        });
      });
      addMenu.addEventListener('keydown', function (event) {
        if (!addItems.length) {
          return;
        }
        var index = addItems.indexOf(document.activeElement);
        if (event.key === 'ArrowDown') {
          event.preventDefault();
          addItems[(index + 1 + addItems.length) % addItems.length].focus();
        } else if (event.key === 'ArrowUp') {
          event.preventDefault();
          addItems[(index - 1 + addItems.length) % addItems.length].focus();
        } else if (event.key === 'Home') {
          event.preventDefault();
          addItems[0].focus();
        } else if (event.key === 'End') {
          event.preventDefault();
          addItems[addItems.length - 1].focus();
        } else if (event.key === 'Escape') {
          event.preventDefault();
          closeAddMenu(true);
        } else if (event.key === 'Tab') {
          closeAddMenu(false);
        }
      });
      document.addEventListener('click', function (event) {
        if (addMenuOpen && !addWrap.contains(event.target)) {
          closeAddMenu(false);
        }
      });
      document.addEventListener('keydown', function (event) {
        if (event.key === 'Escape' && addMenuOpen) {
          closeAddMenu(true);
        }
      });
      addWrap.addEventListener('focusout', function (event) {
        if (addMenuOpen && !addWrap.contains(event.relatedTarget)) {
          closeAddMenu(false);
        }
      });
      document.addEventListener('floating-panel-open', function (event) {
        var source = event.detail && event.detail.source;
        if (source && source !== 'project-add-menu') {
          closeAddMenu(false);
        }
      });
    };
    initProjectAddMenu();

    // 项目组内排序：只调整各分组内部卡片顺序，不改变分组顺序，偏好仅保存在当前浏览器。
    var projectSortRoot = document.querySelector('[data-project-sort]');
    var projectSortButton = document.getElementById('project-sort-button');
    var projectSortValue = document.getElementById('project-sort-value');
    var projectSortMenu = document.getElementById('project-sort-menu');
    if (projectSortRoot && projectSortButton && projectSortValue && projectSortMenu) {
      var projectSortStorageKey = 'ssh-console-x.project-sort';
      var projectSortDefault = 'created_asc';
      var projectSortLabels = {
        created_asc: '最早创建',
        created_desc: '最新创建',
        name_asc: '名称 A→Z',
        name_desc: '名称 Z→A',
        servers_desc: '服务器最多',
        servers_asc: '服务器最少'
      };
      var projectSortModes = {
        created_asc: true,
        created_desc: true,
        name_asc: true,
        name_desc: true,
        servers_desc: true,
        servers_asc: true
      };
      var projectNameCollator = null;
      try {
        if (typeof Intl === 'object' && typeof Intl.Collator === 'function') {
          projectNameCollator = new Intl.Collator('zh-CN', { numeric: true, sensitivity: 'variant' });
        }
      } catch (error) {
        projectNameCollator = null;
      }
      var compareProjectName = function (left, right) {
        if (projectNameCollator) {
          var collated = projectNameCollator.compare(left, right);
          if (collated !== 0) {
            return collated;
          }
        }
        if (left === right) {
          return 0;
        }
        return left < right ? -1 : 1;
      };
      var compareProjectNameThenTime = function (left, right) {
        var nameResult = compareProjectName(left.name, right.name);
        if (nameResult !== 0) {
          return nameResult;
        }
        if (left.createdAt !== right.createdAt) {
          return left.createdAt - right.createdAt;
        }
        return left.index - right.index;
      };
      var projectSortComparators = {
        created_asc: function (left, right) {
          if (left.createdAt !== right.createdAt) {
            return left.createdAt - right.createdAt;
          }
          return compareProjectNameThenTime(left, right);
        },
        created_desc: function (left, right) {
          if (left.createdAt !== right.createdAt) {
            return right.createdAt - left.createdAt;
          }
          return compareProjectNameThenTime(left, right);
        },
        name_asc: function (left, right) {
          var nameResult = compareProjectName(left.name, right.name);
          if (nameResult !== 0) {
            return nameResult;
          }
          if (left.createdAt !== right.createdAt) {
            return left.createdAt - right.createdAt;
          }
          return left.index - right.index;
        },
        name_desc: function (left, right) {
          var nameResult = compareProjectName(left.name, right.name);
          if (nameResult !== 0) {
            return -nameResult;
          }
          if (left.createdAt !== right.createdAt) {
            return left.createdAt - right.createdAt;
          }
          return left.index - right.index;
        },
        servers_desc: function (left, right) {
          if (left.serverCount !== right.serverCount) {
            return right.serverCount - left.serverCount;
          }
          return compareProjectNameThenTime(left, right);
        },
        servers_asc: function (left, right) {
          if (left.serverCount !== right.serverCount) {
            return left.serverCount - right.serverCount;
          }
          return compareProjectNameThenTime(left, right);
        }
      };
      var readStoredProjectSort = function () {
        try {
          var stored = window.localStorage.getItem(projectSortStorageKey);
          if (stored && Object.prototype.hasOwnProperty.call(projectSortModes, stored)) {
            return stored;
          }
          if (stored) {
            window.localStorage.removeItem(projectSortStorageKey);
          }
        } catch (error) {
          // 隐私模式或本地存储被禁用时回退到默认排序。
        }
        return projectSortDefault;
      };
      var saveProjectSort = function (value) {
        try {
          window.localStorage.setItem(projectSortStorageKey, value);
        } catch (error) {
          // 无法持久化时仍在当前页面应用本次排序。
        }
      };
      var applyProjectSort = function (mode) {
        var comparator = projectSortComparators[mode] || projectSortComparators[projectSortDefault];
        Array.prototype.slice.call(document.querySelectorAll('#project-groups .project-group .project-grid')).forEach(function (grid) {
          var cards = Array.prototype.slice.call(grid.querySelectorAll(':scope > .project-card'));
          var entries = cards.map(function (card, index) {
            return {
              card: card,
              name: card.getAttribute('data-project-name') || '',
              createdAt: Number(card.getAttribute('data-project-created-at')) || 0,
              serverCount: Number(card.getAttribute('data-project-server-count')) || 0,
              index: index
            };
          });
          entries.sort(comparator);
          entries.forEach(function (entry) {
            grid.appendChild(entry.card);
          });
        });
      };
      var projectSortOptions = Array.prototype.slice.call(projectSortMenu.querySelectorAll('[data-sort-value]'));
      var projectSortActiveIndex = -1;
      var projectSortOpen = false;
      projectSortOptions.forEach(function (option, index) {
        option.tabIndex = -1;
        if (!option.id) {
          option.id = 'project-sort-option-' + index;
        }
        option.setAttribute('aria-selected', 'false');
      });
      var applyProjectSortSelection = function (mode) {
        if (!Object.prototype.hasOwnProperty.call(projectSortModes, mode)) {
          mode = projectSortDefault;
        }
        var label = projectSortLabels[mode] || projectSortLabels[projectSortDefault];
        projectSortValue.textContent = label;
        projectSortButton.setAttribute('aria-label', '组内排序：' + label);
        projectSortButton.title = '组内排序：' + label;
        projectSortOptions.forEach(function (option) {
          var selected = option.getAttribute('data-sort-value') === mode;
          option.setAttribute('aria-selected', selected ? 'true' : 'false');
        });
        applyProjectSort(mode);
      };
      var setProjectSortActive = function (index) {
        projectSortActiveIndex = index;
        projectSortOptions.forEach(function (option, optionIndex) {
          option.classList.toggle('is-active', optionIndex === index);
        });
        var activeOption = index >= 0 ? projectSortOptions[index] : null;
        if (activeOption) {
          projectSortButton.setAttribute('aria-activedescendant', activeOption.id);
          if (typeof activeOption.scrollIntoView === 'function') {
            activeOption.scrollIntoView({ block: 'nearest' });
          }
        } else {
          projectSortButton.removeAttribute('aria-activedescendant');
        }
      };
      var closeProjectSortMenu = function () {
        projectSortOpen = false;
        projectSortMenu.hidden = true;
        projectSortRoot.classList.remove('is-open');
        projectSortButton.setAttribute('aria-expanded', 'false');
        setProjectSortActive(-1);
      };
      var openProjectSortMenu = function () {
        projectSortOpen = true;
        projectSortMenu.hidden = false;
        projectSortRoot.classList.add('is-open');
        projectSortButton.setAttribute('aria-expanded', 'true');
        var selectedIndex = -1;
        projectSortOptions.forEach(function (option, index) {
          if (option.getAttribute('aria-selected') === 'true') {
            selectedIndex = index;
          }
        });
        setProjectSortActive(selectedIndex);
      };
      var moveProjectSortActive = function (delta) {
        var count = projectSortOptions.length;
        if (!count) {
          return;
        }
        var nextIndex = projectSortActiveIndex;
        if (nextIndex < 0) {
          nextIndex = delta > 0 ? 0 : count - 1;
        } else {
          nextIndex = (nextIndex + delta + count) % count;
        }
        setProjectSortActive(nextIndex);
      };
      var selectProjectSortOption = function (option) {
        if (!option) {
          return;
        }
        var mode = option.getAttribute('data-sort-value') || '';
        if (!Object.prototype.hasOwnProperty.call(projectSortModes, mode)) {
          return;
        }
        saveProjectSort(mode);
        applyProjectSortSelection(mode);
        closeProjectSortMenu();
        projectSortButton.focus({ preventScroll: true });
      };
      projectSortButton.addEventListener('click', function () {
        if (projectSortOpen) {
          closeProjectSortMenu();
        } else {
          openProjectSortMenu();
        }
      });
      projectSortButton.addEventListener('keydown', function (event) {
        if (event.key === 'ArrowDown') {
          event.preventDefault();
          if (!projectSortOpen) {
            openProjectSortMenu();
          }
          moveProjectSortActive(1);
        } else if (event.key === 'ArrowUp') {
          event.preventDefault();
          if (!projectSortOpen) {
            openProjectSortMenu();
          }
          moveProjectSortActive(-1);
        } else if (event.key === 'Enter' || event.key === ' ') {
          if (projectSortOpen && projectSortActiveIndex >= 0) {
            event.preventDefault();
            selectProjectSortOption(projectSortOptions[projectSortActiveIndex]);
          }
        } else if (event.key === 'Escape' && projectSortOpen) {
          event.preventDefault();
          closeProjectSortMenu();
        } else if (event.key === 'Tab') {
          closeProjectSortMenu();
        }
      });
      projectSortMenu.addEventListener('mousedown', function (event) {
        event.preventDefault();
      });
      projectSortOptions.forEach(function (option) {
        option.addEventListener('click', function () {
          selectProjectSortOption(option);
        });
      });
      projectSortRoot.addEventListener('focusout', function (event) {
        if (!projectSortRoot.contains(event.relatedTarget)) {
          closeProjectSortMenu();
        }
      });
      document.addEventListener('click', function (event) {
        if (!projectSortRoot.contains(event.target)) {
          closeProjectSortMenu();
        }
      });
      applyProjectSortSelection(readStoredProjectSort());
    }

    // 搜索框使用统一的清除按钮，替代浏览器原生清除图标
    document.querySelectorAll('.search-box').forEach(function (searchBox) {
      var input = searchBox.querySelector('input[type="search"]');
      if (!input) {
        return;
      }
      var clearButton = document.createElement('button');
      clearButton.type = 'button';
      clearButton.className = 'search-clear-button';
      clearButton.setAttribute('aria-label', '清空搜索');
      clearButton.title = '清空搜索';
      clearButton.textContent = '×';
      clearButton.hidden = true;
      searchBox.appendChild(clearButton);
      var syncClearButton = function () {
        clearButton.hidden = input.value.length === 0;
      };
      clearButton.addEventListener('click', function () {
        if (!input.value) {
          return;
        }
        input.value = '';
        input.dispatchEvent(new Event('input', { bubbles: true }));
        input.focus();
      });
      input.addEventListener('input', syncClearButton);
      input.addEventListener('search', syncClearButton);
      input.addEventListener('change', syncClearButton);
      syncClearButton();
    });

    // 列表页前端即时搜索，计数胶囊使用简洁格式：全部时“N 单位”，过滤时“x / N 单位”
    var bindCardSearch = function (inputId, itemSelector, emptyId, countId, unitLabel, afterFilter) {
      var searchInput = document.getElementById(inputId);
      if (!searchInput) {
        return;
      }
      var items = Array.prototype.slice.call(document.querySelectorAll(itemSelector));
      var emptySearch = document.getElementById(emptyId);
      var countLabel = countId
        ? document.getElementById(countId)
        : null;
      var applyFilter = function () {
        var keyword = searchInput.value.trim().toLowerCase();
        var visible = 0;
        items.forEach(function (item) {
          var text = (item.getAttribute('data-search') || item.textContent || '').toLowerCase();
          var matched = keyword === '' || text.indexOf(keyword) !== -1;
          item.hidden = !matched;
          if (matched) {
            visible += 1;
          }
        });
        if (afterFilter) {
          afterFilter(visible);
        }
        if (emptySearch) {
          emptySearch.hidden = visible !== 0;
        }
        if (countLabel) {
          countLabel.textContent = keyword
            ? visible + ' / ' + items.length + ' ' + unitLabel
            : items.length + ' ' + unitLabel;
        }
      };
      searchInput.addEventListener('input', applyFilter);
    };
    // 同步服务器分组在搜索过滤后的可见性，并标记首个可见分组，
    // 供窄屏卡片分组间距使用，避免隐藏分组仍被 :first-of-type 命中。
    var syncServerGroupVisibility = function () {
      var groups = Array.prototype.slice.call(document.querySelectorAll('#server-table tbody.server-group'));
      var firstVisibleGroup = null;
      groups.forEach(function (group) {
        var header = group.querySelector('tr.server-group-row');
        var visibleRows = Array.prototype.slice.call(group.querySelectorAll('tr.server-row')).filter(function (row) {
          return !row.hidden;
        });
        var hasVisibleRow = visibleRows.length > 0 && !group.hidden;
        group.classList.remove('is-first-visible');
        if (header) {
          header.hidden = !hasVisibleRow;
        }
        if (!hasVisibleRow) {
          return;
        }
        if (!firstVisibleGroup) {
          firstVisibleGroup = group;
        }
      });
      if (firstVisibleGroup) {
        firstVisibleGroup.classList.add('is-first-visible');
      }
    };
    bindCardSearch('server-search', '#server-table tbody tr.server-row', 'server-empty-search', null, '台服务器', function () {
      // 搜索过滤后同步隐藏无可见服务器的分组容器与标题。
      document.querySelectorAll('#server-table tbody.server-group').forEach(function (group) {
        group.hidden = !group.querySelector('tr.server-row:not([hidden])');
      });
      syncServerGroupVisibility();
      // 搜索过滤后取消隐藏服务器的勾选，确保批量连接只作用于当前搜索结果。
      uncheckHiddenServers();
      updateBatchSelection();
      syncServerGroupNav();
      syncServerGroupSticky();
    });
    var syncServerGroupSticky = initServerGroupStickyHeaders();
    syncServerGroupVisibility();
    syncServerGroupSticky();
    bindCardSearch('project-search', '#project-groups .project-card', 'project-empty-search', 'project-count', '个项目', function () {
      // 分组内的项目全部被搜索过滤时隐藏整个分组及其悬浮导航条目。
      document.querySelectorAll('#project-groups .project-group').forEach(function (group) {
        group.hidden = !group.querySelector('.project-card:not([hidden])');
      });
      syncProjectGroupNav();
    });
    bindCardSearch('user-search', '#users-table tbody tr', 'user-empty-search', 'user-count', '位成员');

    // 项目导入文件选择：隐藏原生文件控件，支持点击选择与拖拽放入 .scx-proj 文件
    var formatFileSize = function (bytes) {
      if (typeof bytes !== 'number' || !isFinite(bytes) || bytes < 0) {
        return '';
      }
      if (bytes < 1024) {
        return bytes + ' B';
      }
      if (bytes < 1024 * 1024) {
        return (bytes / 1024).toFixed(1).replace(/\.0$/, '') + ' KiB';
      }
      return (bytes / (1024 * 1024)).toFixed(1).replace(/\.0$/, '') + ' MiB';
    };
    var syncFileDropzone = function (dropzone) {
      var input = dropzone.querySelector('input[type="file"]');
      var label = dropzone.querySelector('.file-dropzone-filename');
      var file = input && input.files && input.files.length > 0 ? input.files[0] : null;
      dropzone.classList.toggle('has-file', Boolean(file));
      if (label) {
        label.textContent = file
          ? file.name + '（' + formatFileSize(file.size) + '）'
          : (input ? '尚未选择文件' : '');
      }
    };
    var assignDroppedFile = function (input, dataTransfer, file) {
      try {
        if (typeof DataTransfer === 'function') {
          var transfer = new DataTransfer();
          transfer.items.add(file);
          input.files = transfer.files;
          if (input.files.length === 1 && input.files[0].name === file.name && input.files[0].size === file.size) {
            return true;
          }
        }
      } catch (error) {
        // 继续尝试直接使用拖放事件的 FileList，兼容不支持构造 DataTransfer 的浏览器。
      }
      try {
        if (dataTransfer && dataTransfer.files && dataTransfer.files.length > 0) {
          input.files = dataTransfer.files;
          return input.files.length > 0;
        }
      } catch (error) {
        return false;
      }
      return false;
    };
    document.querySelectorAll('[data-file-dropzone]').forEach(function (dropzone) {
      var input = dropzone.querySelector('input[type="file"]');
      if (!input) {
        return;
      }
      var dragDepth = 0;
      syncFileDropzone(dropzone);
      input.addEventListener('change', function () {
        syncFileDropzone(dropzone);
      });
      var hasFilePayload = function (event) {
        if (!event.dataTransfer) {
          return false;
        }
        var types = event.dataTransfer.types || [];
        return Array.prototype.indexOf.call(types, 'Files') !== -1 || (event.dataTransfer.files && event.dataTransfer.files.length > 0);
      };
      dropzone.addEventListener('dragenter', function (event) {
        if (!hasFilePayload(event)) {
          return;
        }
        event.preventDefault();
        dragDepth += 1;
        dropzone.classList.add('is-dragover');
      });
      dropzone.addEventListener('dragover', function (event) {
        if (!hasFilePayload(event)) {
          return;
        }
        event.preventDefault();
        if (event.dataTransfer) {
          event.dataTransfer.dropEffect = 'copy';
        }
        dropzone.classList.add('is-dragover');
      });
      dropzone.addEventListener('dragleave', function () {
        dragDepth = Math.max(0, dragDepth - 1);
        if (dragDepth === 0) {
          dropzone.classList.remove('is-dragover');
        }
      });
      dropzone.addEventListener('drop', function (event) {
        if (!event.dataTransfer || !event.dataTransfer.files || event.dataTransfer.files.length === 0) {
          return;
        }
        event.preventDefault();
        dragDepth = 0;
        dropzone.classList.remove('is-dragover');
        var file = event.dataTransfer.files[0];
        if (!assignDroppedFile(input, event.dataTransfer, file)) {
          syncFileDropzone(dropzone);
          showAlert('无法接收拖入文件，请点击选择。');
          return;
        }
        syncFileDropzone(dropzone);
      });
    });

    // 项目导入与导出弹窗：打开对应对话框、关闭弹窗并填充选中项目的导出地址
    var isDialogCloseBlocked = function (dialog) {
      return dialog.id === 'project-export-dialog' && exportInFlight;
    };
    document.querySelectorAll('dialog.modal').forEach(function (dialog) {
      dialog.querySelectorAll('[data-close-dialog]').forEach(function (button) {
        button.addEventListener('click', function () {
          if (!isDialogCloseBlocked(dialog)) {
            dialog.close();
          }
        });
      });
      dialog.addEventListener('click', function (event) {
        if (event.target === dialog && !isDialogCloseBlocked(dialog)) {
          dialog.close();
        }
      });
      dialog.addEventListener('cancel', function (event) {
        if (isDialogCloseBlocked(dialog)) {
          event.preventDefault();
        }
      });
    });
    // 导入项目弹窗：在“项目迁移包”和“SSH 服务器清单”之间切换，并同步表单提交地址、必填与禁用状态。
    var setProjectImportTab = function (dialog, kind) {
      var form = dialog.querySelector('[data-import-form]');
      dialog.querySelectorAll('[data-import-tab]').forEach(function (tab) {
        var active = tab.getAttribute('data-import-tab') === kind;
        tab.classList.toggle('is-active', active);
        tab.setAttribute('aria-selected', active ? 'true' : 'false');
      });
      dialog.querySelectorAll('[data-import-panel]').forEach(function (panel) {
        var active = panel.getAttribute('data-import-panel') === kind;
        panel.hidden = !active;
        panel.querySelectorAll('input, select, textarea').forEach(function (field) {
          field.disabled = !active;
          field.required = active;
        });
      });
      if (form) {
        form.setAttribute('action', kind === 'servers' ? '/projects/import?import_type=servers' : '/projects/import');
      }
    };
    var projectImportDialog = document.getElementById('project-import-dialog');
    if (projectImportDialog) {
      projectImportDialog.querySelectorAll('[data-import-tab]').forEach(function (tab) {
        tab.addEventListener('click', function () {
          setProjectImportTab(projectImportDialog, tab.getAttribute('data-import-tab') || 'package');
        });
      });
      setProjectImportTab(projectImportDialog, 'package');
    }
    document.querySelectorAll('[data-open-dialog]').forEach(function (button) {
      button.addEventListener('click', function () {
        var dialog = document.getElementById(button.getAttribute('data-open-dialog') || '');
        if (!dialog || typeof dialog.showModal !== 'function') {
          return;
        }
        // 每次打开导入弹窗时重置文件选择、输入内容和导入类型，避免上次失败的选择残留。
        if (dialog.id === 'project-import-dialog') {
          var importForm = dialog.querySelector('form');
          if (importForm) {
            importForm.reset();
          }
          setProjectImportTab(dialog, 'package');
          dialog.querySelectorAll('[data-file-dropzone]').forEach(syncFileDropzone);
        }
        dialog.showModal();
      });
    });
    var exportDialog = document.getElementById('project-export-dialog');
    var exportForm = document.getElementById('project-export-form');
    var exportName = document.getElementById('project-export-name');
    var exportIntro = document.getElementById('project-export-intro');
    var exportResultIntro = document.getElementById('project-export-result-intro');
    var exportResultName = document.getElementById('project-export-result-name');
    var exportActions = document.getElementById('project-export-actions');
    var exportDoneActions = document.getElementById('project-export-done-actions');
    var exportPasswordBox = document.getElementById('project-export-password-box');
    var exportPasswordInput = document.getElementById('project-export-password');
    var exportCopyButton = document.getElementById('project-export-copy');
    var exportError = document.getElementById('project-export-error');
    var exportSubmitButton = document.getElementById('project-export-submit');
    var exportCancelButton = document.getElementById('project-export-cancel');
    var exportInFlight = false;
    var exportCopyTimer = null;

    var setExportError = function (message) {
      if (!exportError) {
        return;
      }
      exportError.hidden = !message;
      exportError.textContent = message || '';
    };
    var resetExportDialog = function () {
      exportInFlight = false;
      setExportError('');
      if (exportPasswordBox) {
        exportPasswordBox.hidden = true;
      }
      if (exportPasswordInput) {
        exportPasswordInput.value = '';
      }
      if (exportCopyButton) {
        exportCopyButton.textContent = '复制';
      }
      if (exportSubmitButton) {
        exportSubmitButton.disabled = false;
        exportSubmitButton.textContent = '导出 .scx-proj';
      }
      if (exportCancelButton) {
        exportCancelButton.disabled = false;
      }
      if (exportIntro) {
        exportIntro.hidden = false;
      }
      if (exportResultIntro) {
        exportResultIntro.hidden = true;
      }
      if (exportActions) {
        exportActions.hidden = false;
      }
      if (exportDoneActions) {
        exportDoneActions.hidden = true;
      }
    };
    if (exportDialog) {
      exportDialog.addEventListener('close', function () {
        exportInFlight = false;
        // 关闭弹窗后清空密码，避免残留在页面 DOM 中。
        if (exportPasswordInput) {
          exportPasswordInput.value = '';
        }
      });
    }
    var parseExportFileName = function (disposition) {
      if (!disposition) {
        return '';
      }
      var encoded = /filename\*\s*=\s*UTF-8''([^;]+)/i.exec(disposition);
      if (encoded) {
        try {
          return decodeURIComponent(encoded[1].trim().replace(/^"|"$/g, ''));
        } catch (error) {
          // 忽略编码异常，继续尝试普通 filename
        }
      }
      var plain = /filename\s*=\s*"([^"]+)"|filename\s*=\s*([^;]+)/i.exec(disposition);
      if (plain) {
        return (plain[1] || plain[2] || '').trim();
      }
      return '';
    };
    var triggerExportDownload = function (blob, fileName) {
      var objectUrl = window.URL.createObjectURL(blob);
      var link = document.createElement('a');
      link.href = objectUrl;
      link.download = fileName || 'project.scx-proj';
      link.style.display = 'none';
      document.body.appendChild(link);
      link.click();
      document.body.removeChild(link);
      window.setTimeout(function () {
        window.URL.revokeObjectURL(objectUrl);
      }, 10000);
    };
    if (exportCopyButton && exportPasswordInput) {
      exportCopyButton.addEventListener('click', function () {
        var value = exportPasswordInput.value;
        if (!value) {
          return;
        }
        var markCopied = function () {
          exportCopyButton.textContent = '已复制';
          if (exportCopyTimer) {
            window.clearTimeout(exportCopyTimer);
          }
          exportCopyTimer = window.setTimeout(function () {
            exportCopyButton.textContent = '复制';
          }, 2000);
        };
        var fallbackCopy = function () {
          exportPasswordInput.select();
          try {
            document.execCommand('copy');
          } catch (error) {
            // 忽略复制失败，用户可手动选择输入框内容复制
          }
          markCopied();
        };
        if (navigator.clipboard && navigator.clipboard.writeText) {
          navigator.clipboard.writeText(value).then(markCopied, fallbackCopy);
        } else {
          fallbackCopy();
        }
      });
    }
    document.querySelectorAll('[data-export-project]').forEach(function (button) {
      button.addEventListener('click', function () {
        if (!exportDialog || !exportForm || typeof exportDialog.showModal !== 'function') {
          return;
        }
        exportForm.reset();
        resetExportDialog();
        exportForm.setAttribute('action', button.getAttribute('data-export-action') || '');
        var projectName = button.getAttribute('data-project-name') || '';
        if (exportName) {
          exportName.textContent = projectName;
        }
        if (exportResultName) {
          exportResultName.textContent = projectName;
        }
        exportDialog.showModal();
      });
    });
    if (exportForm) {
      exportForm.addEventListener('submit', function (event) {
        event.preventDefault();
        if (exportInFlight) {
          return;
        }
        resetExportDialog();
        exportInFlight = true;
        if (exportSubmitButton) {
          exportSubmitButton.disabled = true;
          exportSubmitButton.textContent = '正在导出…';
        }
        if (exportCancelButton) {
          exportCancelButton.disabled = true;
        }
        var csrfInput = exportForm.querySelector('input[name="_csrf"]');
        var params = new URLSearchParams();
        params.set('_csrf', csrfInput ? csrfInput.value : '');
        fetch(exportForm.getAttribute('action') || '', {
          method: 'POST',
          credentials: 'same-origin',
          cache: 'no-store',
          headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
          body: params.toString()
        }).then(function (response) {
          if (!response.ok) {
            throw new Error('导出失败（HTTP ' + response.status + '），请刷新页面。');
          }
          var password = response.headers.get('X-Export-Password') || '';
          if (!/^[A-Za-z0-9]{6}$/.test(password)) {
            throw new Error('导出失败：响应缺少导出密码，请刷新页面。');
          }
          var fileName = parseExportFileName(response.headers.get('Content-Disposition') || '');
          return response.blob().then(function (blob) {
            triggerExportDownload(blob, fileName);
            return password;
          });
        }).then(function (password) {
          exportInFlight = false;
          if (exportPasswordInput) {
            exportPasswordInput.value = password;
          }
          if (exportPasswordBox) {
            exportPasswordBox.hidden = false;
          }
          if (exportIntro) {
            exportIntro.hidden = true;
          }
          if (exportResultIntro) {
            exportResultIntro.hidden = false;
          }
          if (exportActions) {
            exportActions.hidden = true;
          }
          if (exportDoneActions) {
            exportDoneActions.hidden = false;
          }
        }).catch(function (error) {
          exportInFlight = false;
          if (exportSubmitButton) {
            exportSubmitButton.disabled = false;
            exportSubmitButton.textContent = '导出 .scx-proj';
          }
          if (exportCancelButton) {
            exportCancelButton.disabled = false;
          }
          setExportError(error && error.message ? error.message : '导出失败，请稍后重试。');
        });
      });
    }
    // 服务器分组重命名弹窗
    var renameGroupDialog = document.getElementById('rename-group-dialog');
    var renameGroupForm = document.getElementById('rename-group-form');
    var renameGroupOld = document.getElementById('rename-group-old');
    var renameGroupInput = document.getElementById('rename-group-input');
    var renameGroupCurrent = document.getElementById('rename-group-current');
    if (renameGroupDialog && renameGroupForm) {
      document.querySelectorAll('.server-group-rename-button').forEach(function (button) {
        button.addEventListener('click', function (event) {
          event.preventDefault();
          event.stopPropagation();
          var groupName = button.getAttribute('data-group') || '';
          if (renameGroupOld) {
            renameGroupOld.value = groupName;
          }
          if (renameGroupCurrent) {
            renameGroupCurrent.textContent = groupName;
          }
          if (renameGroupInput) {
            renameGroupInput.value = groupName === '未分组' ? '' : groupName;
            renameGroupInput.placeholder = groupName === '未分组' ? '输入新的分组名称' : '留空将归入未分组';
          }
          if (typeof renameGroupDialog.showModal === 'function') {
            renameGroupDialog.showModal();
            if (renameGroupInput) {
              window.setTimeout(function () {
                renameGroupInput.focus();
                renameGroupInput.select();
              }, 0);
            }
          }
        });
      });
    }

  // 首次初始化：根据“手动创建 / 导入 CSV”切换项目输入区域及必填状态。
  var setupModeInputs = document.querySelectorAll('input[name="project_mode"]');
  if (setupModeInputs.length) {
    var syncSetupMode = function () {
      var mode = 'manual';
      setupModeInputs.forEach(function (input) {
        if (input.checked) {
          mode = input.value;
        }
      });
      document.querySelectorAll('[data-setup-mode]').forEach(function (section) {
        var active = section.getAttribute('data-setup-mode') === mode;
        section.hidden = !active;
        section.querySelectorAll('input, select, textarea').forEach(function (field) {
          var shouldRequire = active && (field.type === 'file' || field.name === 'project_name');
          field.required = shouldRequire;
          field.disabled = !active;
        });
      });
    };
    setupModeInputs.forEach(function (input) {
      input.addEventListener('change', syncSetupMode);
    });
    syncSetupMode();
  }

  });
})();
