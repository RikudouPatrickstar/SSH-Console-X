(function (global) {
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

  // 终端页面固定占满视口，避免移动端输入聚焦或边界触摸滚动导致顶部栏被带出屏幕。
  var pinTerminalViewport = function () {
    if (window.scrollX !== 0 || window.scrollY !== 0) {
      window.scrollTo(0, 0);
    }
    if (document.documentElement && (document.documentElement.scrollTop || document.documentElement.scrollLeft)) {
      document.documentElement.scrollTop = 0;
      document.documentElement.scrollLeft = 0;
    }
    if (document.body && (document.body.scrollTop || document.body.scrollLeft)) {
      document.body.scrollTop = 0;
      document.body.scrollLeft = 0;
    }
  };
  window.addEventListener('scroll', pinTerminalViewport, { passive: true });
  window.addEventListener('focusin', function () {
    window.setTimeout(pinTerminalViewport, 50);
  });

  // 记录已应用的视口高度，以及视口高度变化（典型是移动端输入法弹起/收起）期间的底部锚点。
  // 高度增加会先撑大 .xterm-viewport 的 clientHeight，浏览器在 xterm refit 前夹紧 scrollTop 并触发 scroll 事件，
  // 让 xterm 误判为用户上翻历史；因此在改高度前捕获底部状态，并跨过整个 fit 过程保留。
  var appliedViewportHeight = 0;
  var viewportTransition = null;
  var VIEWPORT_SETTLE_DELAY_MS = 150;

  // 同步可视视口高度，使底部快捷键栏跟随移动端输入法抬起并在收起后恢复。
  var updateTerminalViewportHeight = function () {
    var viewport = window.visualViewport;
    var height = viewport ? viewport.height : window.innerHeight;
    if (!height || height <= 0) {
      return false;
    }
    // 向下取整，避免缩放后小数像素四舍五入导致页面底边超出可视视口。
    var nextHeight = Math.max(1, Math.floor(height));
    var previousHeight = appliedViewportHeight;
    if (previousHeight === nextHeight) {
      return false;
    }
    if (previousHeight > 0) {
      captureViewportTransition();
    }
    appliedViewportHeight = nextHeight;
    document.documentElement.style.setProperty('--terminal-viewport-height', nextHeight + 'px');
    return true;
  };
  updateTerminalViewportHeight();
  var resizeResponsiveTimer = null;
  window.addEventListener('resize', function () {
    if ((mouseSelectionState && mouseSelectionState.pending && window.innerWidth !== mouseSelectionState.layoutWidth) ||
      (mouseContextMenuState && mouseContextMenuState.pending && window.innerWidth !== mouseContextMenuState.layoutWidth)) {
      resetTerminalMouseSelection();
    }
    // 仅宽度变化（旋转、分屏）会改变坐标基准并退出选择模式；收起输入法只改变高度，不应打断选区。
    if (selectionState && selectionState.active && window.innerWidth !== selectionState.layoutWidth) {
      exitSelectionMode(true);
    }
    updateTerminalViewportHeight();
    scheduleFit();
    pinTerminalViewport();
    if (resizeResponsiveTimer !== null) {
      window.clearTimeout(resizeResponsiveTimer);
    }
    resizeResponsiveTimer = window.setTimeout(function () {
      resizeResponsiveTimer = null;
      applyTerminalResponsiveOptions();
    }, 80);
  });
  window.addEventListener('orientationchange', function () {
    resetTerminalMouseSelection();
    if (selectionState && selectionState.active) {
      exitSelectionMode(true);
    }
    window.setTimeout(function () {
      updateTerminalViewportHeight();
      scheduleFit();
      pinTerminalViewport();
    }, 150);
  });
  if (window.visualViewport) {
    window.visualViewport.addEventListener('resize', function () {
      updateTerminalViewportHeight();
      scheduleFit();
      pinTerminalViewport();
    });
    window.visualViewport.addEventListener('scroll', function () {
      // 部分浏览器收起输入法时只派发 visualViewport scroll 或高度变化晚于 resize，这里同样触发适配。
      if (updateTerminalViewportHeight()) {
        scheduleFit();
      }
      pinTerminalViewport();
    });
  }

  var ns = global.SSHConsoleTerminal = global.SSHConsoleTerminal || {};
  var utils = ns.utils;

  var projectId = page.getAttribute('data-project-id') || '';
  var csrfToken = page.getAttribute('data-csrf') || '';
  var rawMaxUploadMB = parseInt(page.getAttribute('data-max-upload-size-mb') || '', 10);
  var maxUploadSizeMB = !isNaN(rawMaxUploadMB) && rawMaxUploadMB > 0 ? rawMaxUploadMB : 500;
  var backUrl = '/projects/' + encodeURIComponent(projectId);

  // 断线自动重连参数：指数退避，首帧约 1s，封顶 30s，并叠加少量随机抖动避免多标签同时重连。
  var reconnectBaseDelay = 1000;
  var reconnectMaxDelay = 30000;
  var reconnectMaxExponent = 5;
  // 自动重连的最大尝试次数：超过后停止重试，改为提示用户手动重连或刷新页面。
  var reconnectMaxAttempts = 5;
  // 终端缓冲区与输出批处理参数：移动端降低缓冲区并缩小单次写入量，减少主线程阻塞。
  var DESKTOP_SCROLLBACK = 5000;
  var MOBILE_SCROLLBACK = 1000;
  var DESKTOP_FONT_SIZE = 14;
  var MOBILE_FONT_SIZE = 8;
  // 移动端字号随视口短边从手机 8px 平滑增大到平板 12px，避免新尺寸设备落在固定断点之外。
  var TABLET_FONT_SIZE_MAX = 12;
  var TABLET_FONT_RAMP_START = 480;
  var TABLET_FONT_RAMP_END = 1000;
  var OUTPUT_FLUSH_INTERVAL_MS = 16;
  var MOBILE_WRITE_BATCH_BYTES = 16 * 1024;
  var DESKTOP_WRITE_BATCH_BYTES = 64 * 1024;
  var activeTouchScrolling = false;

  // 全局界面元素
  var els = {
    page: page,
    tabbar: document.getElementById('terminal-tabbar'),
    tabsBar: document.getElementById('terminal-tabs'),
    specialKeysBar: document.getElementById('terminal-special-keys'),
    tabsPrevButton: document.getElementById('terminal-tabs-prev'),
    tabsNextButton: document.getElementById('terminal-tabs-next'),
    tabMenu: document.getElementById('terminal-tab-menu'),
    tabMenuButton: document.getElementById('terminal-tab-menu-button'),
    tabMenuPanel: document.getElementById('terminal-tab-menu-panel'),
    panesEl: document.getElementById('terminal-panes'),
    activeTitleEl: document.getElementById('terminal-active-title'),
    activeSubtitleEl: document.getElementById('terminal-active-subtitle'),
    statusEl: document.getElementById('terminal-status'),
    statusText: null,
    syncButton: document.getElementById('terminal-sync-toggle'),
    syncBanner: document.getElementById('terminal-sync-banner'),
    reconnectAllButton: document.getElementById('terminal-reconnect-all'),
    disconnectAllButton: document.getElementById('terminal-disconnect-all'),
    filesToggleButton: document.getElementById('terminal-files-toggle'),
    filesPanel: document.getElementById('files-panel'),
    filesCloseButton: document.getElementById('files-close'),
    filesUpButton: document.getElementById('files-up'),
    filesRefreshButton: document.getElementById('files-refresh'),
    filesPathEl: document.getElementById('files-path'),
    filesConnectionEl: document.getElementById('files-connection'),
    filesModeTagEl: document.getElementById('files-mode-tag'),
    filesFollowButton: document.getElementById('files-follow'),
    filesPanelWarningEl: document.getElementById('files-panel-warning'),
    filesTruncatedHintEl: document.getElementById('files-truncated-hint'),
    filesNoticeEl: document.getElementById('files-notice'),
    filesUploadButton: document.getElementById('files-upload-btn'),
    filesUploadInput: document.getElementById('files-upload-input'),
    filesListEl: document.getElementById('files-list'),
    dropOverlay: document.getElementById('terminal-drop-overlay'),
    dropTargetPathEl: document.getElementById('drop-target-path'),
    transferTray: document.getElementById('transfer-tray'),
    transferList: document.getElementById('transfer-list'),
    transferClearButton: document.getElementById('transfer-clear'),
    copyToggle: document.getElementById('terminal-copy-toggle'),
    pasteButton: document.getElementById('terminal-paste-button'),
    selectionBar: document.getElementById('terminal-selection-bar'),
    selectionInfo: document.getElementById('terminal-selection-info'),
    selectionAllButton: document.getElementById('terminal-selection-all'),
    selectionCopyButton: document.getElementById('terminal-selection-copy'),
    selectionCancelButton: document.getElementById('terminal-selection-cancel'),
    mobileToast: document.getElementById('terminal-mobile-toast'),
    pasteDialog: document.getElementById('terminal-paste-dialog'),
    pasteInput: document.getElementById('terminal-paste-input'),
    pasteSendButton: document.getElementById('terminal-paste-send'),
    pasteCancelButton: document.getElementById('terminal-paste-cancel'),
    pasteCloseButton: document.getElementById('terminal-paste-close')
  };
  els.statusText = els.statusEl ? els.statusEl.querySelector('.status-text') : null;

  var tabDataEl = document.getElementById('terminal-tab-data');
  var tabMetaNodes = tabDataEl ? Array.prototype.slice.call(tabDataEl.querySelectorAll('[data-server-id]')) : [];

  if (typeof Terminal === 'undefined' || typeof FitAddon === 'undefined') {
    if (els.panesEl) {
      els.panesEl.textContent = '终端组件加载失败，请刷新页面。';
    }
    if (els.statusText) {
      els.statusText.textContent = '组件加载失败';
    }
    if (els.statusEl) {
      els.statusEl.setAttribute('data-state', 'error');
    }
    return;
  }

  var resizeTimer = null;
  // 标题栏折叠/展开过渡期间暂缓适配，等最终尺寸稳定后再计算行列与底部位置。
  var fitNotBefore = 0;

  var app = {
    projectId: projectId,
    csrfToken: csrfToken,
    maxUploadSizeMB: maxUploadSizeMB,
    els: els,
    tabs: [],
    activeTab: null,
    syncInputEnabled: false,
    filesPanelOpen: false,
    files: null,
    uploads: null,
    scheduleFit: scheduleFit,
    setConnected: setConnected
  };

  // 初始化文件面板与上传队列模块
  ns.initFiles(app);
  ns.initUploads(app);

  // ===== 标签与页面状态 =====

  function updateSummary() {
    var total = app.tabs.length;
    var connectedCount = app.tabs.filter(function (tab) {
      return tab.connected;
    }).length;
    var connectingCount = app.tabs.filter(function (tab) {
      return tab.status === 'connecting';
    }).length;
    var state = 'error';
    if (total > 0 && connectedCount === total) {
      state = 'connected';
    } else if (connectedCount > 0 || connectingCount > 0) {
      state = 'connecting';
    }
    if (els.statusEl) {
      els.statusEl.setAttribute('data-state', state);
    }
    if (els.statusText) {
      els.statusText.textContent = '已连接 ' + connectedCount + '/' + total;
    }
    if (els.tabMenuButton) {
      var tabMenuLabel = '全部终端（' + total + '）';
      els.tabMenuButton.setAttribute('aria-label', tabMenuLabel);
      els.tabMenuButton.setAttribute('title', tabMenuLabel);
    }
    if (els.tabMenuPanel && !els.tabMenuPanel.hidden) {
      renderTabMenu();
    }
    updateSyncBanner();
  }

  function updateSyncBanner() {
    if (!els.syncBanner) {
      return;
    }
    if (!app.syncInputEnabled) {
      els.syncBanner.hidden = true;
      return;
    }
    var participating = app.tabs.filter(function (tab) {
      return tab.syncEnabled && tab.connected;
    }).length;
    els.syncBanner.hidden = false;
    els.syncBanner.textContent = '同步输入已开启：' + participating +
      ' 台终端同步中，点击标签「同步」可单台退出';
  }

  function updateTabBar() {
    app.tabs.forEach(function (tab) {
      var isActive = tab === app.activeTab;
      tab.el.root.classList.toggle('is-active', isActive);
      tab.el.root.setAttribute('aria-selected', isActive ? 'true' : 'false');
      tab.el.root.setAttribute('tabindex', isActive ? '0' : '-1');
      var showSyncControl = app.syncInputEnabled;
      var joinedSync = app.syncInputEnabled && tab.syncEnabled;
      tab.el.syncBadge.hidden = !showSyncControl;
      tab.el.syncBadge.classList.toggle('is-synced', joinedSync);
      tab.el.syncBadge.textContent = joinedSync ? '⇄ 同步' : '未同步';
      tab.el.syncBadge.setAttribute('aria-pressed', joinedSync ? 'true' : 'false');
      tab.el.syncBadge.title = joinedSync ? '该标签已加入同步输入，点击退出同步' : '该标签未加入同步输入，点击重新加入同步';
    });
    if (app.activeTab && els.tabsBar && app.activeTab.el.root.scrollIntoView) {
      app.activeTab.el.root.scrollIntoView({ block: 'nearest', inline: 'nearest' });
    }
    updateTabScrollControls();
    if (els.tabMenuPanel && !els.tabMenuPanel.hidden) {
      renderTabMenu();
    }
  }

  // 更新标签栏左右滚动按钮的显示与禁用状态。
  function updateTabScrollControls() {
    if (!els.tabsBar || !els.tabsPrevButton || !els.tabsNextButton) {
      return;
    }
    var maxScroll = Math.max(0, els.tabsBar.scrollWidth - els.tabsBar.clientWidth);
    var overflow = maxScroll > 1;
    els.tabsPrevButton.hidden = !overflow;
    els.tabsNextButton.hidden = !overflow;
    els.tabsPrevButton.disabled = !overflow || els.tabsBar.scrollLeft <= 1;
    els.tabsNextButton.disabled = !overflow || els.tabsBar.scrollLeft >= maxScroll - 1;
  }

  // 点击标签栏箭头时按约一屏宽度平滑滚动。
  function scrollTabsByPage(direction) {
    if (!els.tabsBar) {
      return;
    }
    var amount = Math.max(160, Math.floor(els.tabsBar.clientWidth * 0.7));
    if (typeof els.tabsBar.scrollBy === 'function') {
      els.tabsBar.scrollBy({ left: direction * amount, behavior: 'smooth' });
    } else {
      els.tabsBar.scrollLeft += direction * amount;
    }
  }

  // 将终端连接状态转换为下拉列表中的中文标签。
  function tabStatusLabel(state) {
    switch (state) {
      case 'connected':
        return '已连接';
      case 'connecting':
        return '连接中';
      case 'error':
        return '连接失败';
      case 'closed':
        return '已断开';
      default:
        return '连接中';
    }
  }

  // 渲染“全部终端”分组列表，按分组归类展示名称与当前连接状态。
  function renderTabMenu() {
    if (!els.tabMenuPanel) {
      return;
    }
    els.tabMenuPanel.textContent = '';
    var groups = [];
    var groupMap = Object.create(null);
    app.tabs.forEach(function (tab) {
      var groupName = tab.group || '未分组';
      if (!groupMap[groupName]) {
        groupMap[groupName] = { name: groupName, tabs: [] };
        groups.push(groupMap[groupName]);
      }
      groupMap[groupName].tabs.push(tab);
    });
    groups.forEach(function (group) {
      var heading = document.createElement('div');
      heading.className = 'terminal-tab-menu-group';
      heading.textContent = group.name + '（' + group.tabs.length + '）';
      els.tabMenuPanel.appendChild(heading);
      group.tabs.forEach(function (tab) {
        var item = document.createElement('button');
        item.type = 'button';
        item.className = 'terminal-tab-menu-item';
        if (tab === app.activeTab) {
          item.classList.add('is-active');
        }
        item.setAttribute('data-state', tab.status || 'connecting');
        var dot = document.createElement('span');
        dot.className = 'terminal-tab-menu-dot';
        dot.setAttribute('aria-hidden', 'true');
        var name = document.createElement('span');
        name.className = 'terminal-tab-menu-item-name';
        name.textContent = tab.name;
        var status = document.createElement('span');
        status.className = 'terminal-tab-menu-item-status';
        status.textContent = tabStatusLabel(tab.status) + (tab.nestedSSH ? ' · SSH 中' : '');
        item.appendChild(dot);
        item.appendChild(name);
        item.appendChild(status);
        item.addEventListener('click', function () {
          setTabMenuOpen(false);
          activateTab(tab, true);
        });
        els.tabMenuPanel.appendChild(item);
      });
    });
  }

  // 打开或关闭“全部终端”下拉列表。
  function setTabMenuOpen(open) {
    if (!els.tabMenuButton || !els.tabMenuPanel) {
      return;
    }
    if (open) {
      renderTabMenu();
    }
    els.tabMenuPanel.hidden = !open;
    els.tabMenuButton.setAttribute('aria-expanded', open ? 'true' : 'false');
  }

  function updateSyncUI() {
    if (els.syncButton) {
      els.syncButton.setAttribute('aria-pressed', app.syncInputEnabled ? 'true' : 'false');
      els.syncButton.classList.toggle('is-active', app.syncInputEnabled);
      els.syncButton.textContent = app.syncInputEnabled ? '同步输入：开' : '同步输入';
    }
    updateTabBar();
    updateSyncBanner();
  }

  function updateActiveHeader() {
    if (!app.activeTab) {
      return;
    }
    if (els.activeTitleEl) {
      els.activeTitleEl.textContent = app.activeTab.name;
    }
    if (els.activeSubtitleEl) {
      els.activeSubtitleEl.textContent = app.activeTab.group + ' · ' + app.activeTab.address +
        (app.activeTab.nestedSSH ? ' · SSH 中' : '') + ' · 共 ' + app.tabs.length + ' 个终端';
    }
  }

  // 刷新标签的辅助文本与悬停提示，名称始终由服务器名称和当前用户组成。
  function refreshTabLabel(tab) {
    var text = tab.statusText || tabStatusLabel(tab.status);
    var nestedText = tab.nestedSSH ? '，SSH 中' : '';
    tab.el.root.setAttribute('aria-label', tab.group + ' · ' + tab.name + '，' + text + nestedText);
    tab.el.root.title = tab.group + ' · ' + tab.name + (tab.address ? '（' + tab.address + '）' : '') + ' · ' + text + nestedText;
  }

  function updateTabState(tab, state, text) {
    tab.status = state;
    tab.statusText = text;
    tab.el.root.setAttribute('data-state', state);
    refreshTabLabel(tab);
    tab.el.reconnect.hidden = !(state === 'error' || state === 'closed');
    updateSummary();
  }

  // 仅更新终端当前实际用户的显示，不改变配置的登录账号、会话权限或命令日志。
  function setTabUser(tab, username) {
    var nextUser = String(username || '').trim();
    if (!tab || !nextUser || nextUser === tab.currentUser) {
      return;
    }
    tab.currentUser = nextUser;
    tab.name = tab.serverName + ' · ' + nextUser;
    tab.address = nextUser + '@' + tab.hostPort;
    if (tab.el.name) {
      tab.el.name.textContent = tab.name;
    }
    refreshTabLabel(tab);
    app.files.syncFilePanelAccess(tab);
    if (tab === app.activeTab) {
      updateActiveHeader();
    }
    if (els.tabMenuPanel && !els.tabMenuPanel.hidden) {
      renderTabMenu();
    }
  }

  // 终端运行嵌套 SSH 时更新标签保护提示，并同步文件面板暂停状态。
  function setTabNestedSSH(tab, active) {
    var next = Boolean(active);
    if (!tab || tab.nestedSSH === next) {
      return;
    }
    tab.nestedSSH = next;
    if (tab.el.nested) {
      tab.el.nested.hidden = !next;
    }
    refreshTabLabel(tab);
    app.files.syncFilePanelAccess(tab);
    if (tab === app.activeTab) {
      updateActiveHeader();
    }
    if (els.tabMenuPanel && !els.tabMenuPanel.hidden) {
      renderTabMenu();
    }
  }

  // 根据分组名称生成稳定配色索引，保证同一分组在本次终端页中颜色一致。
  function groupToneClass(group) {
    if (!group || group === '未分组') {
      return 'group-tone-neutral';
    }
    var hash = 0;
    for (var i = 0; i < group.length; i++) {
      hash = ((hash << 5) - hash + group.charCodeAt(i)) | 0;
    }
    var index = Math.abs(hash) % 7;
    return 'group-tone-' + index;
  }

  // ===== 终端连接 =====

  function closeSocket(tab) {
    if (!tab.socket) {
      return;
    }
    setTabNestedSSH(tab, false);
    var oldSocket = tab.socket;
    tab.socket = null;
    // 断开连接时丢弃尚未刷出的旧会话输出，避免重连后误确认到新会话。
    tab.outputQueue = [];
    tab.outputQueueBytes = 0;
    if (tab.outputFlushTimer !== null) {
      window.clearTimeout(tab.outputFlushTimer);
      tab.outputFlushTimer = null;
    }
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

  // 判断终端逻辑视口是否位于缓冲区底部；用户浏览历史时不能强行拉回底部。
  function terminalIsAtBottom(tab) {
    var buffer = tab && tab.terminal && tab.terminal.buffer ? tab.terminal.buffer.active : null;
    if (!buffer || typeof buffer.baseY !== 'number' || typeof buffer.viewportY !== 'number') {
      return false;
    }
    return buffer.viewportY >= buffer.baseY;
  }

  // 清理视口高度过渡状态及其延迟校正计时器。
  function clearViewportTransition() {
    if (!viewportTransition) {
      return;
    }
    if (viewportTransition.settleTimer !== null) {
      window.clearTimeout(viewportTransition.settleTimer);
    }
    if (viewportTransition.userScrollTimer !== null) {
      window.clearTimeout(viewportTransition.userScrollTimer);
    }
    viewportTransition = null;
  }

  // 在写入新的视口高度前记录当前终端是否位于底部。
  // 同一次键盘弹起/收起会连续触发多个 resize/scroll 事件，已有过渡沿用已捕获的底部锚点，
  // 不重新读取可能已被浏览器 scrollTop 夹紧污染的 viewportY。
  function captureViewportTransition() {
    if (!app || !app.activeTab || app.activeTab.closed) {
      return;
    }
    var tab = app.activeTab;
    if (viewportTransition && viewportTransition.tab !== tab) {
      clearViewportTransition();
    }
    if (!viewportTransition) {
      viewportTransition = {
        tab: tab,
        atBottom: terminalIsAtBottom(tab),
        fittedHeight: 0,
        userScrolled: false,
        userScrollTop: 0,
        userScrollTimer: null,
        settleTimer: null
      };
    }
  }

  // 记录用户滚动意图并启动短时清理计时器。这里只保存当前 scrollTop 基线，
  // 不直接改写底部锚点；触摸滑动、滚轮已到边界等未实际滚动的情况会随计时器自动失效。
  function markViewportUserScroll() {
    if (!viewportTransition || !app.activeTab || viewportTransition.tab !== app.activeTab) {
      return;
    }
    var transition = viewportTransition;
    var tab = transition.tab;
    var viewport = tab && tab.paneEl ? tab.paneEl.querySelector('.xterm-viewport') : null;
    if (!viewport) {
      return;
    }
    if (!transition.userScrolled) {
      transition.userScrolled = true;
      transition.userScrollTop = viewport.scrollTop;
    }
    if (transition.userScrollTimer !== null) {
      window.clearTimeout(transition.userScrollTimer);
    }
    transition.userScrollTimer = window.setTimeout(function () {
      if (viewportTransition !== transition) {
        return;
      }
      transition.userScrollTimer = null;
      transition.userScrolled = false;
    }, 200);
  }

  // 用户手势滚动 .xterm-viewport 后，仅在 scrollTop 确实变化时按 xterm 更新后的逻辑位置
  // 刷新底部锚点，避免浏览器夹紧 scrollTop 产生的滚动事件被误判为用户浏览历史。
  function handleTerminalViewportScroll(event) {
    var transition = viewportTransition;
    if (!transition || !transition.userScrolled || !app.activeTab || transition.tab !== app.activeTab) {
      return;
    }
    var target = event.target;
    if (!target || !target.classList || !target.classList.contains('xterm-viewport')) {
      return;
    }
    var scrollTop = target.scrollTop;
    if (typeof scrollTop !== 'number' || scrollTop === transition.userScrollTop) {
      return;
    }
    transition.userScrollTop = scrollTop;
    var tab = transition.tab;
    // 等 xterm 自己的 scroll 监听处理完 viewportY 后再读取逻辑位置。
    window.setTimeout(function () {
      if (viewportTransition !== transition || !tab || tab.closed) {
        return;
      }
      transition.atBottom = terminalIsAtBottom(tab);
    }, 0);
    if (transition.userScrollTimer !== null) {
      window.clearTimeout(transition.userScrollTimer);
    }
    transition.userScrollTimer = window.setTimeout(function () {
      if (viewportTransition !== transition) {
        return;
      }
      transition.userScrollTimer = null;
      transition.userScrolled = false;
    }, 200);
  }

  // 视口高度稳定后补查一次高度与窗口偏移，处理输入法收起后延迟到达的 visualViewport 事件
  // 以及 xterm 异步刷新导致的 scrollTop 残留。仅当锚点仍为底部时才重新贴底。
  function scheduleViewportSettle(tab, transition) {
    if (!transition || viewportTransition !== transition) {
      return;
    }
    if (transition.settleTimer !== null) {
      window.clearTimeout(transition.settleTimer);
    }
    transition.settleTimer = window.setTimeout(function () {
      transition.settleTimer = null;
      if (viewportTransition !== transition) {
        return;
      }
      if (!tab || tab.closed || tab !== app.activeTab || tab.paneEl.hidden) {
        clearViewportTransition();
        return;
      }
      var heightBefore = appliedViewportHeight;
      updateTerminalViewportHeight();
      if (appliedViewportHeight !== heightBefore || transition.fittedHeight !== appliedViewportHeight) {
        scheduleFit();
        return;
      }
      pinTerminalViewport();
      if (transition.atBottom) {
        restoreTerminalBottom(tab);
      }
      clearViewportTransition();
    }, VIEWPORT_SETTLE_DELAY_MS);
  }

  // fit 改变行数后显式恢复底部锚点，确保新增行不会把最后一行留在可视区下方。
  function restoreTerminalBottom(tab) {
    if (!tab || tab.closed || tab !== app.activeTab) {
      return;
    }
    try {
      tab.terminal.scrollToBottom();
    } catch (error) {
      return;
    }
    var pin = function () {
      if (tab !== app.activeTab || tab.closed || !terminalIsAtBottom(tab)) {
        return;
      }
      try {
        tab.terminal.scrollToBottom();
      } catch (error) {
        // 终端已销毁时忽略。
      }
    };
    window.requestAnimationFrame(pin);
  }

  // 用渲染后的实际像素尺寸校正 FitAddon 结果，并保留少量余量，避免缩放取整造成右侧和底部裁切。
  function clampTerminalToHost(tab) {
    var hostEl = tab.paneEl.querySelector('.terminal-host');
    var viewportEl = tab.paneEl.querySelector('.xterm-viewport');
    var screenEl = tab.paneEl.querySelector('.xterm-screen');
    if (!hostEl || !viewportEl || !screenEl) {
      return;
    }
    var terminal = tab.terminal;
    for (var attempt = 0; attempt < 3; attempt++) {
      var hostRect = hostEl.getBoundingClientRect();
      var viewportRect = viewportEl.getBoundingClientRect();
      var screenRect = screenEl.getBoundingClientRect();
      if (hostRect.height <= 0 || viewportRect.width <= 0 || screenRect.width <= 0 || screenRect.height <= 0) {
        return;
      }
      // 宽度需要扣除纵向滚动条实际占位；高度以 host 为准，避免出现横向滚动条后可视高度被二次压缩。
      var widthScale = viewportEl.offsetWidth > 0 ? viewportEl.clientWidth / viewportEl.offsetWidth : 1;
      var availableWidth = viewportRect.width * widthScale;
      var availableHeight = hostRect.height;
      var cellWidth = screenRect.width / terminal.cols;
      var cellHeight = screenRect.height / terminal.rows;
      var removeCols = Math.max(0, Math.ceil((screenRect.width - availableWidth - 0.5) / cellWidth));
      var removeRows = Math.max(0, Math.ceil((screenRect.height - availableHeight - 0.5) / cellHeight));
      // 移动端在首次校正时额外留出一列一行，抵消非整数缩放下的边缘取整误差。
      if (attempt === 0 && isMobileTerminalLayout()) {
        removeCols = Math.max(removeCols, 1);
        removeRows = Math.max(removeRows, 1);
      }
      if (removeCols === 0 && removeRows === 0) {
        return;
      }
      var newCols = Math.max(2, terminal.cols - removeCols);
      var newRows = Math.max(1, terminal.rows - removeRows);
      if (newCols === terminal.cols && newRows === terminal.rows) {
        return;
      }
      terminal.resize(newCols, newRows);
    }
  }

  // 低 DPR 或非整数缩放下 Canvas 后备尺寸容易与 CSS 单元格尺寸不一致，改用默认 DOM 渲染器。
  function shouldUseCanvasRenderer() {
    return isMobileTerminalLayout() && (window.devicePixelRatio || 1) >= 2;
  }

  function fitAndResize(tab) {
    if (!tab || tab.closed || tab !== app.activeTab || tab.paneEl.hidden) {
      // 提前返回时清理属于该标签的过渡状态，避免定时器与锚点长期残留。
      if (tab && viewportTransition && viewportTransition.tab === tab) {
        clearViewportTransition();
      }
      return;
    }
    // 视口高度过渡期间使用变化前捕获的底部锚点，避免浏览器夹紧 scrollTop 产生的滚动事件让判断失效。
    var transition = viewportTransition && viewportTransition.tab === tab ? viewportTransition : null;
    var wasAtBottom = transition ? transition.atBottom : terminalIsAtBottom(tab);
    try {
      tab.fitAddon.fit();
      clampTerminalToHost(tab);
    } catch (error) {
      // fit 或尺寸校正异常时收敛过渡状态，防止后续延迟校正反复触发或锚点残留。
      if (transition) {
        clearViewportTransition();
      }
      return;
    }
    if (wasAtBottom) {
      restoreTerminalBottom(tab);
    }
    if (tab.socket && tab.socket.readyState === WebSocket.OPEN) {
      utils.sendJSON(tab, { type: 'resize', cols: tab.terminal.cols, rows: tab.terminal.rows });
    }
    if (transition) {
      transition.fittedHeight = appliedViewportHeight;
      scheduleViewportSettle(tab, transition);
    }
  }

  function scheduleFit() {
    window.clearTimeout(resizeTimer);
    var delay = 100;
    var now = Date.now();
    if (fitNotBefore > now + delay) {
      delay = fitNotBefore - now;
    }
    resizeTimer = window.setTimeout(function () {
      resizeTimer = null;
      if (app.activeTab) {
        fitAndResize(app.activeTab);
      }
    }, delay);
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
      app.files.clearCommandCwdTimers(tab);
      if (tab === app.activeTab) {
        app.uploads.resetDragState();
      }
    }
    if (tab === app.activeTab) {
      app.files.updateFilesConnectionUI(tab);
      if (app.filesPanelOpen) {
        app.files.renderFileList(tab);
      }
    }
    updateSummary();
  }

  // 向浏览器对应的 WebSocket 发送输出确认字节数，驱动服务端输出背压。
  function sendTerminalAck(socket, bytes) {
    if (!socket || socket.readyState !== WebSocket.OPEN || bytes <= 0) {
      return;
    }
    try {
      socket.send(JSON.stringify({ type: 'ack', bytes: bytes }));
    } catch (error) {
      // 连接已断开时忽略确认发送失败。
    }
  }

  // 将终端输出加入缓冲队列，等待合并后统一写入 xterm。
  function enqueueTerminalOutput(tab, chunk) {
    if (!tab || tab.closed || !chunk || chunk.length === 0) {
      return;
    }
    tab.outputQueue.push(chunk);
    tab.outputQueueBytes += chunk.length;
    scheduleTerminalOutputFlush(tab);
  }

  // 调度下一次输出写入；后台标签或复制模式期间暂不写入终端，已有待执行任务或正在写入时不重复调度。
  function scheduleTerminalOutputFlush(tab) {
    if (!tab || tab.closed || tab !== app.activeTab || tab.outputWriting || tab.outputFlushTimer !== null) {
      return;
    }
    if (selectionState && selectionState.active) {
      return;
    }
    tab.outputFlushTimer = window.setTimeout(function () {
      tab.outputFlushTimer = null;
      flushTerminalOutput(tab);
    }, OUTPUT_FLUSH_INTERVAL_MS);
  }

  // 切回标签时继续写入其积压输出；后端流控保证后台标签的待处理数据有上限。
  function resumeTerminalOutput(tab) {
    if (tab && !tab.closed && tab.outputQueue.length > 0) {
      scheduleTerminalOutputFlush(tab);
    }
  }

  // 触摸滚动结束后恢复所有标签积压输出的写入。
  function resumeTerminalOutputAfterScroll() {
    if (selectionState && selectionState.active) {
      return;
    }
    app.tabs.forEach(function (tab) {
      if (tab && !tab.closed && tab.outputQueue.length > 0) {
        scheduleTerminalOutputFlush(tab);
      }
    });
  }

  // 按批次合并输出并写入 xterm，写入完成后向对应连接发送 ACK。
  function flushTerminalOutput(tab) {
    if (!tab || tab.closed || tab !== app.activeTab || tab.outputWriting || tab.outputQueue.length === 0) {
      return;
    }
    // 手指正在滚动或处于复制模式时暂缓写入 xterm，避免选区坐标变化或输出干扰选择，结束后再继续追平输出。
    if (activeTouchScrolling || (selectionState && selectionState.active)) {
      return;
    }
    var maxBatch = isMobileTerminalLayout() ? MOBILE_WRITE_BATCH_BYTES : DESKTOP_WRITE_BATCH_BYTES;
    var remainingBudget = maxBatch;
    var chunks = [];
    var totalBytes = 0;
    while (tab.outputQueue.length > 0 && remainingBudget > 0) {
      var chunk = tab.outputQueue[0];
      if (chunk.length <= remainingBudget) {
        chunks.push(chunk);
        tab.outputQueue.shift();
        totalBytes += chunk.length;
        tab.outputQueueBytes -= chunk.length;
        remainingBudget -= chunk.length;
      } else {
        chunks.push(chunk.subarray(0, remainingBudget));
        tab.outputQueue[0] = chunk.subarray(remainingBudget);
        totalBytes += remainingBudget;
        tab.outputQueueBytes -= remainingBudget;
        remainingBudget = 0;
      }
    }
    if (totalBytes === 0) {
      if (tab.outputQueue.length > 0) {
        scheduleTerminalOutputFlush(tab);
      }
      return;
    }
    var combined = new Uint8Array(totalBytes);
    var offset = 0;
    chunks.forEach(function (part) {
      combined.set(part, offset);
      offset += part.length;
    });
    var socket = tab.socket;
    tab.outputWriting = true;
    tab.terminal.write(combined, function () {
      tab.outputWriting = false;
      sendTerminalAck(socket, totalBytes);
      if (tab.closed) {
        tab.outputQueue = [];
        tab.outputQueueBytes = 0;
        return;
      }
      if (tab.outputQueue.length > 0) {
        scheduleTerminalOutputFlush(tab);
      }
    });
  }

  // ===== 终端快捷键与修饰键 =====

  // 刷新快捷键栏中 Ctrl / Alt / Shift 的选中状态。
  function updateSpecialKeyUI() {
    if (!els.specialKeysBar) {
      return;
    }
    var modifiers = app.activeTab && app.activeTab.modifiers
      ? app.activeTab.modifiers
      : { ctrl: false, alt: false, shift: false };
    els.specialKeysBar.querySelectorAll('[data-modifier]').forEach(function (button) {
      var name = button.getAttribute('data-modifier');
      var active = Boolean(modifiers[name]);
      button.classList.toggle('is-active', active);
      button.setAttribute('aria-pressed', active ? 'true' : 'false');
    });
  }

  // 清除指定标签的修饰键状态。
  function resetTabModifiers(tab) {
    if (!tab || !tab.modifiers) {
      return;
    }
    tab.modifiers.ctrl = false;
    tab.modifiers.alt = false;
    tab.modifiers.shift = false;
    if (tab === app.activeTab) {
      updateSpecialKeyUI();
    }
  }

  // 将字符转换为 Ctrl 组合对应的控制字符。
  function applyControlModifier(ch) {
    if (!ch) {
      return ch;
    }
    var code = ch.charCodeAt(0);
    if (code >= 97 && code <= 122) {
      return String.fromCharCode(code - 96);
    }
    if (code >= 65 && code <= 90) {
      return String.fromCharCode(code - 64);
    }
    switch (ch) {
      case '@':
      case ' ':
        return '\x00';
      case '[':
        return '\x1b';
      case '\\':
        return '\x1c';
      case ']':
        return '\x1d';
      case '^':
        return '\x1e';
      case '_':
        return '\x1f';
      case '?':
        return '\x7f';
      default:
        return ch;
    }
  }

  var shiftSymbolMap = {
    '1': '!', '2': '@', '3': '#', '4': '$', '5': '%', '6': '^', '7': '&', '8': '*', '9': '(', '0': ')',
    '-': '_', '=': '+', '[': '{', ']': '}', '\\': '|', ';': ':', "'": '"', ',': '<', '.': '>', '/': '?', '`': '~'
  };

  // 将当前标签的 Ctrl / Alt / Shift 状态应用到软键盘输入，发送后自动清除修饰状态。
  function applyTerminalModifiers(tab, data) {
    if (!tab || !tab.modifiers) {
      return data;
    }
    var modifiers = tab.modifiers;
    if (!modifiers.ctrl && !modifiers.alt && !modifiers.shift) {
      return data;
    }
    var result = data;
    if (typeof data === 'string' && data.length === 1) {
      var code = data.charCodeAt(0);
      if (modifiers.shift) {
        if (code >= 97 && code <= 122) {
          result = String.fromCharCode(code - 32);
        } else if (shiftSymbolMap[data]) {
          result = shiftSymbolMap[data];
        }
      }
      if (modifiers.ctrl) {
        result = applyControlModifier(result);
      }
      if (modifiers.alt) {
        result = '\x1b' + result;
      }
    }
    resetTabModifiers(tab);
    return result;
  }

  // 根据当前修饰键与终端光标键模式生成快捷键对应的转义序列。
  function buildSpecialKeySequence(key, modifiers, applicationCursorKeys) {
    modifiers = modifiers || {};
    var shift = Boolean(modifiers.shift);
    var alt = Boolean(modifiers.alt);
    var ctrl = Boolean(modifiers.ctrl);
    var modCode = 1 + (shift ? 1 : 0) + (alt ? 2 : 0) + (ctrl ? 4 : 0);
    var cursorKey = function (letter) {
      if (modCode > 1) {
        return '\x1b[1;' + modCode + letter;
      }
      // 远端程序启用 application cursor keys 模式时使用 SS3 序列，否则使用 CSI 序列。
      return (applicationCursorKeys ? '\x1bO' : '\x1b[') + letter;
    };
    var tildeKey = function (number) {
      return modCode > 1 ? '\x1b[' + number + ';' + modCode + '~' : '\x1b[' + number + '~';
    };
    switch (key) {
      case 'esc':
        return '\x1b';
      case 'tab':
        return shift ? '\x1b[Z' : '\t';
      case 'up':
        return cursorKey('A');
      case 'down':
        return cursorKey('B');
      case 'right':
        return cursorKey('C');
      case 'left':
        return cursorKey('D');
      case 'home':
        return cursorKey('H');
      case 'end':
        return cursorKey('F');
      case 'pgup':
        return tildeKey(5);
      case 'pgdn':
        return tildeKey(6);
      case 'del':
        return tildeKey(3);
      default:
        return '';
    }
  }

  // 处理快捷键栏按钮：修饰键切换状态，其他按键发送到当前活动终端。
  function dispatchSpecialKey(key, modifier) {
    var tab = app.activeTab;
    if (!tab) {
      return;
    }
    if (modifier) {
      if (!tab.modifiers) {
        tab.modifiers = { ctrl: false, alt: false, shift: false };
      }
      tab.modifiers[modifier] = !tab.modifiers[modifier];
      updateSpecialKeyUI();
      return;
    }
    if (!tab.connected) {
      resetTabModifiers(tab);
      return;
    }
    var applicationCursorKeys = Boolean(tab.terminal && tab.terminal.modes && tab.terminal.modes.applicationCursorKeysMode);
    var sequence = buildSpecialKeySequence(key, tab.modifiers, applicationCursorKeys);
    resetTabModifiers(tab);
    if (sequence) {
      handleTabInput(tab, sequence);
    }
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
      if (message.type === 'user') {
        setTabUser(tab, message.username);
      } else if (message.type === 'nested_ssh') {
        setTabNestedSSH(tab, Boolean(message.active));
      } else if (message.type === 'connected') {
        tab.failed = false;
        tab.autoReconnect = true;
        tab.reconnectAttempts = 0;
        updateTabState(tab, 'connected', '已连接');
        setConnected(tab, true);
        fitAndResize(tab);
        if (tab === app.activeTab) {
          tab.terminal.focus();
          if (app.filesPanelOpen) {
            if (tab.panelFollowCwd) {
              app.files.loadFiles(tab, null);
            } else if (tab.browsePath) {
              app.files.loadFiles(tab, tab.browsePath);
            } else {
              app.files.loadFiles(tab, null);
            }
          }
        }
      } else if (message.type === 'cwd') {
        if (message.path) {
          app.files.setTerminalCwd(tab, message.path, false);
        }
      } else if (message.type === 'error') {
        tab.failed = true;
        tab.autoReconnect = false;
        setConnected(tab, false);
        setTabNestedSSH(tab, false);
        updateTabState(tab, 'error', '连接失败');
        tab.terminal.write('\r\n\x1b[31m连接失败：' + message.message + '\x1b[0m\r\n');
      } else if (message.type === 'closed') {
        tab.remoteClosed = true;
        tab.autoReconnect = false;
        setConnected(tab, false);
        setTabNestedSSH(tab, false);
        updateTabState(tab, 'closed', '已断开');
        tab.terminal.write('\r\n\x1b[33m' + (message.message || '远程会话已结束') + '\x1b[0m\r\n');
      }
      return;
    }
    // 二进制帧为 SSH 终端输出，先入队合并，避免每个数据帧直接占用主线程。
    tab.lastTerminalOutputAt = Date.now();
    enqueueTerminalOutput(tab, new Uint8Array(event.data));
    app.files.noteTerminalOutput(tab);
  }

  function scheduleReconnect(tab) {
    if (!tab || tab.closed || tab.manualClose || !tab.autoReconnect) {
      return;
    }
    if (tab.reconnectAttempts >= reconnectMaxAttempts) {
      // 连续自动重连失败达到上限，停止重试并提示用户手动处理（例如会话过期需重新登录）。
      tab.autoReconnect = false;
      updateTabState(tab, 'error', '连接失败');
      tab.terminal.write('\r\n\x1b[31m自动重连失败，请检查网络或刷新页面。\x1b[0m\r\n');
      return;
    }
    var exponent = Math.min(tab.reconnectAttempts, reconnectMaxExponent);
    var delay = reconnectBaseDelay * Math.pow(2, exponent);
    if (delay > reconnectMaxDelay) {
      delay = reconnectMaxDelay;
    }
    // 叠加最多 30% 的随机抖动，避免多个标签在同一时刻集中重连。
    delay = delay + Math.floor(Math.random() * delay * 0.3);
    tab.reconnectAttempts++;
    updateTabState(tab, 'connecting', '连接中断，' + Math.max(1, Math.round(delay / 1000)) + ' 秒后自动重连…');
    tab.reconnectTimer = window.setTimeout(function () {
      tab.reconnectTimer = null;
      if (tab.closed || tab.manualClose || !tab.autoReconnect) {
        return;
      }
      connectTab(tab);
    }, delay);
  }

  function connectTab(tab) {
    if (!tab || tab.closed) {
      return;
    }
    window.clearTimeout(tab.reconnectTimer);
    tab.reconnectTimer = null;
    // 先标记为未连接，关闭旧连接时不会因退出嵌套 SSH 而重新加载文件目录。
    setConnected(tab, false);
    closeSocket(tab);
    tab.manualClose = false;
    tab.failed = false;
    tab.remoteClosed = false;
    tab.autoReconnect = true;
    // 重连会建立新的 SSH 会话，先恢复为配置的登录账号和普通状态，待服务端识别后再更新。
    setTabUser(tab, tab.accountUsername);
    setTabNestedSSH(tab, false);
    updateTabState(tab, 'connecting', '正在连接…');

    var scheme = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    var url = scheme + '//' + window.location.host + '/ws/terminal?project=' + encodeURIComponent(projectId) +
      '&server=' + encodeURIComponent(tab.id) + '&account=' + encodeURIComponent(tab.accountId) +
      '&session=' + encodeURIComponent(tab.token) + '&csrf=' + encodeURIComponent(tab.csrfToken);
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
        setTabNestedSSH(tab, false);
        updateTabState(tab, 'error', '连接异常');
      }
    };

    socket.onclose = function () {
      if (tab.socket !== socket) {
        return;
      }
      setConnected(tab, false);
      setTabNestedSSH(tab, false);
      if (tab.manualClose) {
        updateTabState(tab, 'closed', '已断开');
        return;
      }
      if (tab.remoteClosed) {
        updateTabState(tab, 'closed', '已断开');
        return;
      }
      if (tab.failed) {
        // 网络层错误（onerror）走到这里时，若未被服务端明确拒绝，则自动重连。
        if (tab.autoReconnect) {
          scheduleReconnect(tab);
          return;
        }
        updateTabState(tab, 'error', '连接失败');
        return;
      }
      // 意外断开（未收到服务端 error/closed 消息）：自动重连。
      if (tab.autoReconnect) {
        scheduleReconnect(tab);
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
    tab.autoReconnect = false;
    window.clearTimeout(tab.reconnectTimer);
    tab.reconnectTimer = null;
    setConnected(tab, false);
    closeSocket(tab);
    updateTabState(tab, 'closed', '已断开');
    if (tab === app.activeTab && app.filesPanelOpen) {
      app.files.renderFileList(tab);
    }
  }

  function handleTabInput(tab, data) {
    if (tab.closed || !tab.connected) {
      return;
    }
    utils.sendInput(tab, data);
    if (utils.hasNewline(data)) {
      app.files.scheduleCwdRefreshAfterCommand(tab);
    } else {
      app.files.cancelCommandTracking(tab);
    }
    if (!app.syncInputEnabled || !tab.syncEnabled) {
      return;
    }
    app.tabs.forEach(function (other) {
      if (other === tab || other.closed || !other.connected || !other.syncEnabled) {
        return;
      }
      utils.sendInput(other, data);
      if (utils.hasNewline(data)) {
        app.files.scheduleCwdRefreshAfterCommand(other);
      } else {
        app.files.cancelCommandTracking(other);
      }
    });
  }

  // ===== 标签切换与关闭 =====

  function activateTab(tab, focus) {
    if (!tab || tab.closed) {
      return;
    }
    if (app.activeTab === tab) {
      if (focus && !selectionState.active) {
        tab.terminal.focus();
      }
      return;
    }
    resetTerminalMouseSelection();
    clearViewportTransition();
    if (selectionState.active) {
      exitSelectionMode(true);
    }
    if (app.activeTab) {
      app.activeTab.paneEl.hidden = true;
      // 离开仍在执行命令的标签时标记目录过期，切回后重新加载。
      if (app.activeTab.awaitingCommandCwd) {
        app.activeTab.filesLoaded = false;
      }
    }
    app.activeTab = tab;
    tab.paneEl.hidden = false;
    updateSpecialKeyUI();
    updateTabBar();
    updateActiveHeader();
    if (app.filesPanelOpen && tab.connected && !tab.filesLoaded) {
      if (tab.panelFollowCwd || !tab.browsePath) {
        app.files.loadFiles(tab, null);
      } else {
        app.files.loadFiles(tab, tab.browsePath);
      }
    }
    app.files.syncFilesPanelToActive();
    scheduleFit();
    window.requestAnimationFrame(function () {
      if (app.activeTab === tab && !tab.closed) {
        fitAndResize(tab);
        // 尺寸适配完成后再写入后台积压输出，避免按旧列数换行。
        resumeTerminalOutput(tab);
        if (focus !== false) {
          tab.terminal.focus();
        }
      }
    });
  }

  function closeTerminalPage() {
    try {
      window.close();
    } catch (error) {
      // 忽略关闭异常，继续执行回退逻辑。
    }
    window.setTimeout(function () {
      if (!window.closed) {
        window.location.replace(backUrl);
      }
    }, 200);
  }

  function closeTab(tab) {
    if (!tab || tab.closed) {
      return;
    }
    resetTerminalMouseSelection();
    if (viewportTransition && viewportTransition.tab === tab) {
      clearViewportTransition();
    }
    if (selectionState.active && (selectionState.tab === tab || app.activeTab === tab)) {
      exitSelectionMode(false);
    }
    if (app.tabs.length <= 1) {
      tab.closed = true;
      tab.manualClose = true;
      tab.autoReconnect = false;
      window.clearTimeout(tab.reconnectTimer);
      tab.reconnectTimer = null;
      closeSocket(tab);
      closeTerminalPage();
      return;
    }
    var index = app.tabs.indexOf(tab);
    if (index < 0) {
      return;
    }
    tab.closed = true;
    tab.manualClose = true;
    tab.autoReconnect = false;
    window.clearTimeout(tab.reconnectTimer);
    tab.reconnectTimer = null;
    closeSocket(tab);
    tab.outputQueue = [];
    tab.outputQueueBytes = 0;
    if (tab.outputFlushTimer !== null) {
      window.clearTimeout(tab.outputFlushTimer);
      tab.outputFlushTimer = null;
    }
    app.uploads.cancelTabTransfers(tab);
    if (tab.el.root.parentNode) {
      tab.el.root.parentNode.removeChild(tab.el.root);
    }
    if (tab.paneEl.parentNode) {
      tab.paneEl.parentNode.removeChild(tab.paneEl);
    }
    app.tabs.splice(index, 1);
    try {
      tab.terminal.dispose();
    } catch (error) {
      // 忽略销毁异常
    }
    if (app.activeTab === tab) {
      app.activeTab = null;
      updateSummary();
      updateSyncUI();
      var nextIndex = Math.min(index, app.tabs.length - 1);
      activateTab(app.tabs[nextIndex], true);
    } else {
      updateSummary();
      updateSyncUI();
      updateActiveHeader();
      if (app.filesPanelOpen) {
        app.files.syncFilesPanelToActive();
      }
    }
  }

  function enableSyncInput() {
    app.syncInputEnabled = true;
    app.tabs.forEach(function (tab) {
      tab.syncEnabled = true;
    });
    updateSyncUI();
    if (app.activeTab) {
      app.activeTab.terminal.focus();
    }
  }

  function toggleSyncInput() {
    if (!app.syncInputEnabled) {
      var message = '确认开启同步输入？输入将同时发送到所有参与同步的终端。';
      if (global.SSHConsoleModal) {
        global.SSHConsoleModal.confirm({
          title: '开启同步输入',
          message: message,
          confirmText: '开启'
        }).then(function (confirmed) {
          if (confirmed) {
            enableSyncInput();
          }
        });
      } else if (window.confirm(message)) {
        enableSyncInput();
      }
      return;
    }
    app.syncInputEnabled = false;
    updateSyncUI();
    if (app.activeTab) {
      app.activeTab.terminal.focus();
    }
  }

  function toggleTabSync(tab) {
    if (!app.syncInputEnabled) {
      return;
    }
    tab.syncEnabled = !tab.syncEnabled;
    updateSyncUI();
  }

  function reconnectAllTabs() {
    app.tabs.forEach(function (tab) {
      tab.reconnectAttempts = 0;
      connectTab(tab);
    });
    if (app.activeTab) {
      app.activeTab.terminal.focus();
    }
  }

  function disconnectAllTabs() {
    app.tabs.forEach(function (tab) {
      disconnectTab(tab);
    });
  }

  // ===== 单个终端标签创建 =====

  function createTab(meta) {
    var id = meta.getAttribute('data-server-id') || '';
    var accountId = meta.getAttribute('data-account-id') || '';
    var serverName = meta.getAttribute('data-server-name') || id;
    var accountUsername = meta.getAttribute('data-account-username') || '';
    var host = meta.getAttribute('data-server-host') || '';
    var port = meta.getAttribute('data-server-port') || '';
    var name = serverName + (accountUsername ? ' · ' + accountUsername : '');
    var group = meta.getAttribute('data-server-group') || '未分组';
    var address = accountUsername + '@' + host + ':' + port;
    var token = meta.getAttribute('data-terminal-session') || '';
    var csrfToken = meta.getAttribute('data-terminal-csrf') || '';
    var apiBase = '/api/projects/' + encodeURIComponent(projectId) + '/servers/' + encodeURIComponent(id) + '/files';

    var paneEl = document.createElement('div');
    paneEl.className = 'terminal-container terminal-pane';
    paneEl.hidden = true;
    paneEl.setAttribute('aria-label', name + ' SSH 终端');
    els.panesEl.appendChild(paneEl);

    // FitAddon 只扣除终端元素自身的 padding，因此 xterm 必须挂载到无内边距的直接父容器，
    // 外层 .terminal-container 负责边距和底部留白，避免计算行数时多算导致最后一行被裁切。
    var hostEl = document.createElement('div');
    hostEl.className = 'terminal-host';
    paneEl.appendChild(hostEl);

    var tabEl = document.createElement('div');
    tabEl.className = 'terminal-tab';
    tabEl.setAttribute('role', 'tab');
    tabEl.setAttribute('tabindex', '-1');
    tabEl.setAttribute('aria-selected', 'false');
    tabEl.setAttribute('data-state', 'connecting');
    tabEl.title = group + ' · ' + name + (address ? '（' + address + '）' : '');

    var dotEl = document.createElement('span');
    dotEl.className = 'terminal-tab-dot';
    dotEl.setAttribute('aria-hidden', 'true');
    var groupEl = document.createElement('span');
    groupEl.className = 'terminal-tab-group ' + groupToneClass(group);
    groupEl.textContent = group;
    groupEl.title = '分组：' + group;
    var nameEl = document.createElement('span');
    nameEl.className = 'terminal-tab-name';
    nameEl.textContent = name;
    var nestedBadge = document.createElement('span');
    nestedBadge.className = 'terminal-tab-nested';
    nestedBadge.textContent = 'SSH 中';
    nestedBadge.title = '正在运行嵌套 SSH';
    nestedBadge.hidden = true;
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
    tabEl.appendChild(groupEl);
    tabEl.appendChild(nameEl);
    tabEl.appendChild(nestedBadge);
    tabEl.appendChild(syncBadge);
    tabEl.appendChild(reconnectButton);
    tabEl.appendChild(closeButton);

    var mobileLayout = isMobileTerminalLayout();
    var terminal = new Terminal({
      cursorBlink: !mobileLayout,
      cursorStyle: 'bar',
      fontSize: getTerminalFontSize(),
      lineHeight: 1.2,
      scrollback: mobileLayout ? MOBILE_SCROLLBACK : DESKTOP_SCROLLBACK,
      fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Monaco, Consolas, "Liberation Mono", "Noto Sans Mono CJK SC", monospace',
      theme: {
        background: '#171717',
        foreground: '#e5e5e5',
        cursor: '#d4d4d4',
        cursorAccent: '#171717',
        selectionBackground: 'rgba(212, 212, 212, 0.28)',
        black: '#404040',
        red: '#f87171',
        green: '#4ade80',
        yellow: '#facc15',
        blue: '#60a5fa',
        magenta: '#c084fc',
        cyan: '#22d3ee',
        white: '#e5e5e5',
        brightBlack: '#737373',
        brightRed: '#fca5a5',
        brightGreen: '#86efac',
        brightYellow: '#fde047',
        brightBlue: '#93c5fd',
        brightMagenta: '#d8b4fe',
        brightCyan: '#67e8f9',
        brightWhite: '#fafafa'
      }
    });
    var fitAddon = new FitAddon.FitAddon();
    terminal.loadAddon(fitAddon);
    // 高分屏移动设备使用 Canvas 渲染器降低滚动开销；缩放笔记本或桌面模拟改用 DOM 渲染器保证几何一致。
    if (typeof CanvasAddon !== 'undefined' && shouldUseCanvasRenderer()) {
      try {
        terminal.loadAddon(new CanvasAddon.CanvasAddon());
      } catch (error) {
        // Canvas 渲染器不可用时退回 xterm 默认渲染器。
      }
    }
    terminal.open(hostEl);

    var tab = {
      id: id,
      accountId: accountId,
      serverName: serverName,
      hostPort: host + ':' + port,
      accountUsername: accountUsername,
      currentUser: accountUsername,
      nestedSSH: false,
      filePanelPaused: false,
      name: name,
      group: group,
      address: address,
      token: token,
      csrfToken: csrfToken,
      apiBase: apiBase,
      el: {
        root: tabEl,
        dot: dotEl,
        name: nameEl,
        nested: nestedBadge,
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
      autoReconnect: true,
      reconnectAttempts: 0,
      reconnectTimer: null,
      connected: false,
      status: 'connecting',
      syncEnabled: true,
      modifiers: { ctrl: false, alt: false, shift: false },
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
      outputQueue: [],
      outputQueueBytes: 0,
      outputFlushTimer: null,
      outputWriting: false,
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
      tab.reconnectAttempts = 0;
      connectTab(tab);
      if (tab === app.activeTab) {
        tab.terminal.focus();
      }
    });
    closeButton.addEventListener('click', function (event) {
      event.stopPropagation();
      closeTab(tab);
    });
    terminal.onData(function (data) {
      handleTabInput(tab, applyTerminalModifiers(tab, data));
    });
    terminal.onSelectionChange(function () {
      handleTerminalSelectionChange(tab);
    });

    els.tabsBar.appendChild(tabEl);
    return tab;
  }

  // ===== 移动端终端文字选择、复制与粘贴 =====

  // xterm 的选区依赖鼠标事件，移动端触摸只触发滚动且 Canvas/DOM 文本均不可原生选中，
  // 因此通过显式“复制模式”接管单指拖动，并用 xterm 公开选区 API 完成选字与复制。
  var selectionState = {
    active: false,
    tab: null,
    pointerId: null,
    pointerX: 0,
    pointerY: 0,
    anchor: null,
    current: null,
    layoutWidth: 0
  };
  // 真实鼠标选区自动复制状态：按下终端屏幕区域后建立，松开时在 window 冒泡阶段统一处理。
  // 通过 pointerType 区分实际输入设备，不依赖移动端/桌面端布局判断。
  var mouseSelectionState = {
    pending: false,
    pointerId: null,
    tab: null,
    selectionChanged: false,
    layoutWidth: 0
  };
  // 真实鼠标右键粘贴状态：按下终端屏幕区域后建立，在 contextmenu 事件中读取并清理。
  // 不能等到 mouseup 就清理，因为部分平台的 contextmenu 在 mouseup 之后才触发。
  var mouseContextMenuState = {
    pending: false,
    pointerId: null,
    tab: null,
    layoutWidth: 0,
    timer: null,
    clipboardPromise: null,
    requestId: 0
  };
  var clipboardReadRequestSeq = 0;
  // 剪贴板读取被拒后，当前页面后续右键直接交还给浏览器原生菜单，避免重复拦截。
  var rightClickDirectPasteUnavailable = false;
  var selectionAutoScroll = {
    rafId: null
  };
  var selectionToolbarTimer = null;
  var mobileToastTimer = null;
  var pasteDialogTab = null;
  var pasteDialogFocusTerminal = false;

  // 获取终端屏幕区域，用于统一换算单元格坐标与上下边缘自动滚动热区。
  function getTerminalScreenRect(tab) {
    if (!tab || tab.closed || !tab.terminal || !tab.paneEl) {
      return null;
    }
    var screenEl = tab.paneEl.querySelector('.xterm-screen');
    if (!screenEl) {
      return null;
    }
    var rect = screenEl.getBoundingClientRect();
    if (rect.width <= 0 || rect.height <= 0) {
      return null;
    }
    return rect;
  }

  // 将屏幕坐标换算为终端单元格坐标：row 为视口行，bufferRow 为包含回滚缓冲的绝对行。
  function getTerminalCellFromPoint(tab, clientX, clientY) {
    var rect = getTerminalScreenRect(tab);
    if (!rect) {
      return null;
    }
    var cols = tab.terminal.cols;
    var rows = tab.terminal.rows;
    if (cols <= 0 || rows <= 0) {
      return null;
    }
    var col = Math.floor((clientX - rect.left) / (rect.width / cols));
    var row = Math.floor((clientY - rect.top) / (rect.height / rows));
    col = Math.max(0, Math.min(cols - 1, col));
    row = Math.max(0, Math.min(rows - 1, row));
    return {
      col: col,
      row: row,
      bufferRow: row + tab.terminal.buffer.active.viewportY
    };
  }

  // 计算指针距离终端上下边缘的滚动方向和速度；位于热区外返回 null。
  function getSelectionAutoScrollConfig(tab, clientY) {
    var rect = getTerminalScreenRect(tab);
    if (!rect) {
      return null;
    }
    var rows = tab.terminal.rows;
    if (rows <= 0) {
      return null;
    }
    var edgeSize = Math.max(20, Math.min(48, (rect.height / rows) * 2.5));
    var direction = 0;
    var intensity = 0;
    if (clientY <= rect.top + edgeSize) {
      direction = -1;
      intensity = (rect.top + edgeSize - clientY) / edgeSize;
    } else if (clientY >= rect.bottom - edgeSize) {
      direction = 1;
      intensity = (clientY - (rect.bottom - edgeSize)) / edgeSize;
    } else {
      return null;
    }
    var lines = 1;
    if (intensity >= 1.6) {
      lines = 3;
    } else if (intensity >= 0.8) {
      lines = 2;
    }
    return { direction: direction, lines: lines };
  }

  function stopSelectionAutoScroll() {
    if (selectionAutoScroll.rafId !== null) {
      window.cancelAnimationFrame(selectionAutoScroll.rafId);
      selectionAutoScroll.rafId = null;
    }
  }

  // 边缘自动滚动由 requestAnimationFrame 驱动，每帧滚动后按最新视口扩展选区。
  function scheduleSelectionAutoScroll() {
    if (selectionAutoScroll.rafId !== null ||
      !selectionState.active ||
      selectionState.pointerId === null ||
      !selectionState.anchor) {
      return;
    }
    selectionAutoScroll.rafId = window.requestAnimationFrame(runSelectionAutoScroll);
  }

  function runSelectionAutoScroll() {
    selectionAutoScroll.rafId = null;
    if (!selectionState.active || selectionState.pointerId === null || !selectionState.anchor) {
      return;
    }
    var tab = selectionState.tab;
    if (!tab || tab.closed || !tab.terminal || tab !== app.activeTab) {
      stopSelectionAutoScroll();
      return;
    }
    var config = getSelectionAutoScrollConfig(tab, selectionState.pointerY);
    if (!config) {
      return;
    }
    var before = tab.terminal.buffer.active.viewportY;
    try {
      tab.terminal.scrollLines(config.direction * config.lines);
    } catch (error) {
      stopSelectionAutoScroll();
      return;
    }
    var after = tab.terminal.buffer.active.viewportY;
    setSelectionCurrentFromPoint(tab, selectionState.pointerX, selectionState.pointerY);
    if (after !== before) {
      selectionAutoScroll.rafId = window.requestAnimationFrame(runSelectionAutoScroll);
    }
  }

  // xterm 的 select(column, row, length) 使用缓冲区绝对行号和连续单元格长度，可跨行选中。
  function selectTerminalRange(tab, anchor, current) {
    if (!tab || tab.closed || !tab.terminal || !anchor || !current) {
      return;
    }
    var cols = tab.terminal.cols;
    var startIndex = anchor.bufferRow * cols + anchor.col;
    var endIndex = current.bufferRow * cols + current.col;
    var minIndex = Math.min(startIndex, endIndex);
    var maxIndex = Math.max(startIndex, endIndex);
    try {
      tab.terminal.select(minIndex % cols, Math.floor(minIndex / cols), maxIndex - minIndex + 1);
    } catch (error) {
      // 终端已销毁或参数异常时忽略选区更新。
    }
  }

  // 根据指针位置更新选区终点；单元格未变化时跳过重复的 select 调用。
  function setSelectionCurrentFromPoint(tab, clientX, clientY) {
    if (!selectionState.anchor) {
      return false;
    }
    var cell = getTerminalCellFromPoint(tab, clientX, clientY);
    if (!cell) {
      return false;
    }
    if (selectionState.current &&
      cell.bufferRow === selectionState.current.bufferRow &&
      cell.col === selectionState.current.col) {
      return true;
    }
    selectionState.current = cell;
    selectTerminalRange(tab, selectionState.anchor, cell);
    return true;
  }

  // 刷新选择操作条上的字数与复制按钮状态。
  function updateSelectionToolbar() {
    if (!els.selectionBar) {
      return;
    }
    var tab = selectionState.tab || app.activeTab;
    var text = '';
    if (tab && !tab.closed && tab.terminal) {
      try {
        text = tab.terminal.getSelection() || '';
      } catch (error) {
        text = '';
      }
    }
    if (els.selectionInfo) {
      els.selectionInfo.textContent = text ? ('已选 ' + text.length + ' 字') : '在终端上拖动选择文字';
    }
    if (els.selectionCopyButton) {
      els.selectionCopyButton.disabled = !text;
    }
  }

  // 选区变化可能非常频繁，节流刷新字数与复制按钮，避免长选区反复提取文本阻塞拖动。
  function scheduleSelectionToolbarUpdate() {
    if (!selectionState.active || selectionToolbarTimer !== null) {
      return;
    }
    selectionToolbarTimer = window.setTimeout(function () {
      selectionToolbarTimer = null;
      if (selectionState.active) {
        updateSelectionToolbar();
      }
    }, 80);
  }

  function handleTerminalSelectionChange(tab) {
    if (selectionState.active) {
      if (selectionState.tab === tab) {
        scheduleSelectionToolbarUpdate();
      }
      return;
    }
    // xterm 在鼠标松开并更新最终选区后触发该回调，只打标，不在拖动过程中直接写剪贴板。
    if (mouseSelectionState.pending && mouseSelectionState.tab === tab) {
      mouseSelectionState.selectionChanged = true;
    }
  }

  // 清理待处理的右键粘贴状态；计时器用于兜底处理未触发 contextmenu 的异常手势。
  function resetTerminalMouseContextMenu() {
    mouseContextMenuState.pending = false;
    mouseContextMenuState.pointerId = null;
    mouseContextMenuState.tab = null;
    mouseContextMenuState.layoutWidth = 0;
    mouseContextMenuState.clipboardPromise = null;
    mouseContextMenuState.requestId = 0;
    if (mouseContextMenuState.timer !== null) {
      window.clearTimeout(mouseContextMenuState.timer);
      mouseContextMenuState.timer = null;
    }
  }

  // 只有安全上下文且剪贴板读取 API 可用时才接管右键；公网 HTTP 直接走浏览器原生菜单。
  function canUseTerminalDirectRightClickPaste() {
    if (rightClickDirectPasteUnavailable || !window.isSecureContext) {
      return false;
    }
    var clipboard = navigator.clipboard;
    return Boolean(clipboard && typeof clipboard.readText === 'function');
  }

  // 清理待处理的鼠标选区状态，覆盖切标签、失焦、取消触摸/指针和布局变化等中断场景。
  function resetTerminalMouseSelection() {
    mouseSelectionState.pending = false;
    mouseSelectionState.pointerId = null;
    mouseSelectionState.tab = null;
    mouseSelectionState.selectionChanged = false;
    mouseSelectionState.layoutWidth = 0;
    // 右键粘贴与左键自动复制共享生命周期清理，避免焦点丢失或布局变化后残留待处理手势。
    resetTerminalMouseContextMenu();
  }

  function enterSelectionMode() {
    var tab = app.activeTab;
    if (!tab || tab.closed || !tab.terminal) {
      return;
    }
    resetTerminalMouseSelection();
    stopSelectionAutoScroll();
    if (selectionToolbarTimer !== null) {
      window.clearTimeout(selectionToolbarTimer);
      selectionToolbarTimer = null;
    }
    selectionState.active = true;
    selectionState.tab = tab;
    selectionState.pointerId = null;
    selectionState.pointerX = 0;
    selectionState.pointerY = 0;
    selectionState.anchor = null;
    selectionState.current = null;
    selectionState.layoutWidth = window.innerWidth;
    // 进入复制模式时收起键盘并解除触摸滚动状态；此时暂停终端输出，保证选区稳定。
    activeTouchScrolling = false;
    if (tab.outputFlushTimer !== null) {
      window.clearTimeout(tab.outputFlushTimer);
      tab.outputFlushTimer = null;
    }
    try {
      tab.terminal.blur();
    } catch (error) {
      // 忽略失焦异常。
    }
    try {
      tab.terminal.clearSelection();
    } catch (error) {
      // 忽略清除选区异常。
    }
    resetTabModifiers(tab);
    if (els.page) {
      els.page.classList.add('is-selecting');
    }
    if (els.copyToggle) {
      els.copyToggle.setAttribute('aria-pressed', 'true');
    }
    if (els.selectionBar) {
      els.selectionBar.hidden = false;
    }
    // 操作条在终端上方独立占位，显示后立即重算行列并保留底部锚点。
    fitAndResize(tab);
    updateSelectionToolbar();
  }

  function exitSelectionMode(clearSelection) {
    if (!selectionState.active) {
      return;
    }
    var tab = selectionState.tab || app.activeTab;
    stopSelectionAutoScroll();
    if (selectionToolbarTimer !== null) {
      window.clearTimeout(selectionToolbarTimer);
      selectionToolbarTimer = null;
    }
    selectionState.active = false;
    selectionState.tab = null;
    selectionState.pointerId = null;
    selectionState.pointerX = 0;
    selectionState.pointerY = 0;
    selectionState.anchor = null;
    selectionState.current = null;
    if (els.page) {
      els.page.classList.remove('is-selecting');
    }
    if (els.copyToggle) {
      els.copyToggle.setAttribute('aria-pressed', 'false');
    }
    if (els.selectionBar) {
      els.selectionBar.hidden = true;
    }
    if (clearSelection !== false && tab && !tab.closed && tab.terminal) {
      try {
        tab.terminal.clearSelection();
      } catch (error) {
        // 忽略清除选区异常。
      }
    }
    // 退出复制模式后操作条让出空间，先重算行列再恢复当前终端积压输出的写入。
    if (tab && !tab.closed && tab === app.activeTab) {
      fitAndResize(tab);
      resumeTerminalOutput(tab);
    }
  }

  function showTerminalMobileToast(message) {
    if (!els.mobileToast) {
      return;
    }
    els.mobileToast.textContent = message;
    els.mobileToast.hidden = false;
    if (mobileToastTimer !== null) {
      window.clearTimeout(mobileToastTimer);
    }
    mobileToastTimer = window.setTimeout(function () {
      mobileToastTimer = null;
      if (els.mobileToast) {
        els.mobileToast.hidden = true;
      }
    }, 2000);
  }

  // 优先使用异步剪贴板 API，非安全上下文或权限被拒时回退到临时 textarea + execCommand。
  function copyTextWithFallback(text, onSuccess, onFailure) {
    var fallbackCopy = function () {
      var textarea = document.createElement('textarea');
      textarea.value = text;
      textarea.setAttribute('readonly', '');
      textarea.setAttribute('aria-hidden', 'true');
      textarea.style.position = 'fixed';
      textarea.style.top = '0';
      textarea.style.left = '-9999px';
      textarea.style.opacity = '0';
      document.body.appendChild(textarea);
      var copied = false;
      try {
        textarea.focus();
        textarea.select();
        textarea.setSelectionRange(0, text.length);
        copied = document.execCommand('copy');
      } catch (error) {
        copied = false;
      }
      if (textarea.parentNode) {
        textarea.parentNode.removeChild(textarea);
      }
      if (copied) {
        onSuccess();
      } else {
        onFailure();
      }
    };
    if (navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
      navigator.clipboard.writeText(text).then(onSuccess, fallbackCopy);
      return;
    }
    fallbackCopy();
  }

  // 鼠标选区自动复制与复制模式按钮共用该路径，确保剪贴板回退和提示行为一致。
  function copyTerminalSelectionText(tab, text, options) {
    options = options || {};
    var restoreFocus = function () {
      if (!options.focusTerminal || !tab || tab.closed || tab !== app.activeTab || !tab.terminal) {
        return;
      }
      try {
        tab.terminal.focus();
      } catch (error) {
        // 忽略聚焦异常，避免影响剪贴板结果提示。
      }
    };
    copyTextWithFallback(text, function () {
      showTerminalMobileToast('已复制 ' + text.length + ' 字');
      restoreFocus();
      if (options.exitSelectionMode) {
        exitSelectionMode(true);
      }
    }, function () {
      showTerminalMobileToast('复制失败，请检查浏览器剪贴板权限');
      restoreFocus();
    });
  }

  function copySelectedTerminalText() {
    var tab = selectionState.tab || app.activeTab;
    if (!tab || tab.closed || !tab.terminal) {
      return;
    }
    var text = '';
    try {
      text = tab.terminal.getSelection() || '';
    } catch (error) {
      text = '';
    }
    if (!text) {
      showTerminalMobileToast('请先拖动选择文字');
      updateSelectionToolbar();
      return;
    }
    copyTerminalSelectionText(tab, text, { exitSelectionMode: true });
  }

  // 通过 xterm 的 paste 写入内容，自动处理换行与 bracketed paste 模式。
  // options.focusTerminal 供真实鼠标粘贴使用，移动端按钮不抢占输入焦点。
  function pasteTextIntoTab(tab, text, options) {
    options = options || {};
    if (!text) {
      showTerminalMobileToast('没有可粘贴的内容');
      return false;
    }
    if (!tab || tab.closed || !tab.terminal || tab !== app.activeTab) {
      showTerminalMobileToast('终端已切换，未粘贴');
      return false;
    }
    if (!tab.connected) {
      showTerminalMobileToast('当前终端未连接');
      return false;
    }
    if (selectionState.active) {
      exitSelectionMode(true);
    }
    // 避免残留的 Ctrl / Alt / Shift 将粘贴内容首字符转换成控制序列。
    resetTabModifiers(tab);
    try {
      tab.terminal.paste(text);
    } catch (error) {
      showTerminalMobileToast('粘贴失败');
      return false;
    }
    showTerminalMobileToast('已粘贴 ' + text.length + ' 字');
    if (options.focusTerminal && !tab.closed && tab === app.activeTab && tab.terminal) {
      try {
        tab.terminal.focus();
      } catch (error) {
        // 忽略聚焦异常，避免影响粘贴结果提示。
      }
    }
    return true;
  }

  function resetTerminalPasteDialog() {
    pasteDialogTab = null;
    pasteDialogFocusTerminal = false;
    if (els.pasteInput) {
      els.pasteInput.value = '';
    }
    if (els.pasteSendButton) {
      els.pasteSendButton.disabled = true;
    }
  }

  function closeTerminalPasteDialog() {
    resetTerminalPasteDialog();
    if (els.pasteDialog && els.pasteDialog.open) {
      try {
        els.pasteDialog.close();
      } catch (error) {
        // 忽略弹窗关闭异常。
      }
    }
  }

  // 非安全上下文、权限被拒或浏览器不支持读取剪贴板时，提供手动长按粘贴弹窗。
  function openTerminalPasteDialog(tab, options) {
    options = options || {};
    if (!tab || tab.closed || !tab.connected || tab !== app.activeTab) {
      showTerminalMobileToast('当前终端未连接');
      return;
    }
    if (!els.pasteDialog || !els.pasteInput || typeof els.pasteDialog.showModal !== 'function') {
      var fallbackText = window.prompt('请输入要粘贴到终端的内容');
      if (fallbackText) {
        pasteTextIntoTab(tab, fallbackText, options);
      }
      return;
    }
    pasteDialogTab = tab;
    pasteDialogFocusTerminal = Boolean(options.focusTerminal);
    els.pasteInput.value = '';
    if (els.pasteSendButton) {
      els.pasteSendButton.disabled = true;
    }
    try {
      els.pasteDialog.showModal();
    } catch (error) {
      resetTerminalPasteDialog();
      var promptText = window.prompt('请输入要粘贴到终端的内容');
      if (promptText) {
        pasteTextIntoTab(tab, promptText, options);
      }
      return;
    }
    try {
      els.pasteInput.focus({ preventScroll: true });
    } catch (error) {
      try {
        els.pasteInput.focus();
      } catch (focusError) {
        // 忽略自动聚焦失败，用户仍可手动点击输入框。
      }
    }
  }

  function confirmTerminalPasteDialog() {
    if (!els.pasteInput) {
      return;
    }
    var text = els.pasteInput.value;
    var tab = pasteDialogTab;
    var focusTerminal = pasteDialogFocusTerminal;
    if (!text) {
      try {
        els.pasteInput.focus({ preventScroll: true });
      } catch (error) {
        // 忽略聚焦异常。
      }
      return;
    }
    closeTerminalPasteDialog();
    pasteTextIntoTab(tab, text, { focusTerminal: focusTerminal });
  }

  function pasteFromClipboard(options) {
    options = options || {};
    var tab = app.activeTab;
    if (!tab || tab.closed || !tab.terminal) {
      return;
    }
    if (!tab.connected) {
      showTerminalMobileToast('当前终端未连接');
      return;
    }
    if (selectionState.active) {
      exitSelectionMode(true);
    }
    var clipboard = navigator.clipboard;
    if (!clipboard || typeof clipboard.readText !== 'function') {
      openTerminalPasteDialog(tab, options);
      return;
    }
    var readPromise;
    try {
      readPromise = clipboard.readText();
    } catch (error) {
      openTerminalPasteDialog(tab, options);
      return;
    }
    readPromise.then(function (text) {
      if (tab !== app.activeTab || tab.closed || selectionState.active) {
        return;
      }
      if (!tab.connected) {
        showTerminalMobileToast('当前终端未连接');
        return;
      }
      if (!text) {
        showTerminalMobileToast('剪贴板为空');
        return;
      }
      pasteTextIntoTab(tab, text, options);
    }, function () {
      if (tab !== app.activeTab || tab.closed || selectionState.active) {
        return;
      }
      if (!tab.connected) {
        showTerminalMobileToast('当前终端未连接');
        return;
      }
      openTerminalPasteDialog(tab, options);
    });
  }

  // 右键直接粘贴复用 pointerdown 阶段发起的剪贴板读取结果；失败时不再弹出移动端粘贴框。
  function pasteTerminalClipboardPromise(tab, readPromise, requestId, options) {
    options = options || {};
    readPromise.then(function (text) {
      if (requestId !== clipboardReadRequestSeq) {
        return;
      }
      if (tab !== app.activeTab || tab.closed || selectionState.active) {
        return;
      }
      if (!tab.connected) {
        showTerminalMobileToast('当前终端未连接');
        return;
      }
      if (!text) {
        showTerminalMobileToast('剪贴板为空');
        return;
      }
      pasteTextIntoTab(tab, text, options);
    }, function () {
      if (requestId !== clipboardReadRequestSeq) {
        return;
      }
      if (tab !== app.activeTab || tab.closed) {
        return;
      }
      rightClickDirectPasteUnavailable = true;
      showTerminalMobileToast('无法读取剪贴板，下次右键将显示浏览器菜单');
    });
  }

  // 仅当真实鼠标按键按在活动终端的屏幕区域内时才建立待处理状态，
  // 排除滚动条、工具栏以及触摸产生的兼容鼠标事件；左键用于自动复制，右键用于粘贴。
  function handleTerminalMousePointerDown(event) {
    resetTerminalMouseSelection();
    if (selectionState.active || event.pointerType !== 'mouse') {
      return;
    }
    var tab = app.activeTab;
    if (!tab || tab.closed || !tab.terminal || !tab.paneEl) {
      return;
    }
    var screenEl = tab.paneEl.querySelector('.xterm-screen');
    if (!screenEl || typeof screenEl.contains !== 'function' || !screenEl.contains(event.target)) {
      return;
    }
    if (event.button === 0) {
      mouseSelectionState.pending = true;
      mouseSelectionState.pointerId = event.pointerId;
      mouseSelectionState.tab = tab;
      mouseSelectionState.selectionChanged = false;
      mouseSelectionState.layoutWidth = window.innerWidth;
      return;
    }
    if (event.button !== 2) {
      return;
    }
    if (!canUseTerminalDirectRightClickPaste()) {
      return;
    }
    // 在 pointerdown 用户手势内发起读取，避免等到 contextmenu 时浏览器不再认可用户手势。
    var clipboardPromise;
    try {
      clipboardPromise = navigator.clipboard.readText();
    } catch (error) {
      rightClickDirectPasteUnavailable = true;
      return;
    }
    if (!clipboardPromise || typeof clipboardPromise.then !== 'function') {
      rightClickDirectPasteUnavailable = true;
      return;
    }
    // 未触发 contextmenu 时也要消费可能的拒绝，避免产生未处理的 Promise 拒绝。
    if (typeof clipboardPromise.catch === 'function') {
      clipboardPromise.catch(function () {});
    }
    clipboardReadRequestSeq += 1;
    mouseContextMenuState.pending = true;
    mouseContextMenuState.pointerId = event.pointerId;
    mouseContextMenuState.tab = tab;
    mouseContextMenuState.layoutWidth = window.innerWidth;
    mouseContextMenuState.clipboardPromise = clipboardPromise;
    mouseContextMenuState.requestId = clipboardReadRequestSeq;
    mouseContextMenuState.timer = window.setTimeout(resetTerminalMouseContextMenu, 2000);
  }

  function handleTerminalMousePointerCancel(event) {
    if ((mouseSelectionState.pending && event.pointerId === mouseSelectionState.pointerId) ||
      (mouseContextMenuState.pending && event.pointerId === mouseContextMenuState.pointerId)) {
      resetTerminalMouseSelection();
    }
  }

  // 安全上下文下接管真实鼠标右键并直接粘贴；不可用或读取失败后交还浏览器原生菜单。
  function handleTerminalContextMenu(event) {
    if (selectionState.active) {
      event.preventDefault();
      resetTerminalMouseContextMenu();
      return;
    }
    if (!mouseContextMenuState.pending) {
      return;
    }
    // 清理会原地修改状态对象，必须在 reset 前取出所属标签和读取结果，避免后续判断读到被清空的数据。
    var tab = mouseContextMenuState.tab;
    var clipboardPromise = mouseContextMenuState.clipboardPromise;
    var requestId = mouseContextMenuState.requestId;
    resetTerminalMouseContextMenu();
    if (!clipboardPromise || requestId !== clipboardReadRequestSeq) {
      return;
    }
    if (!tab || tab.closed || !tab.terminal || tab !== app.activeTab || !tab.paneEl) {
      return;
    }
    var screenEl = tab.paneEl.querySelector('.xterm-screen');
    if (!screenEl || typeof screenEl.contains !== 'function' || !screenEl.contains(event.target)) {
      return;
    }
    // 阻止浏览器默认菜单与 xterm 自带右键处理，避免弹出菜单或意外改动选区。
    event.preventDefault();
    event.stopPropagation();
    pasteTerminalClipboardPromise(tab, clipboardPromise, requestId, { focusTerminal: true });
  }

  // xterm 在 document 的 mouseup 中更新选区并触发 onSelectionChange，
  // window 冒泡阶段可读取最终选区，并在一次手势结束时只复制一次。
  function handleTerminalMouseUp(event) {
    if (!mouseSelectionState.pending) {
      return;
    }
    // 清理状态会原地修改 mouseSelectionState，因此必须在 reset 前保存基础值，避免后续判断读到被清空的数据。
    var selectionChanged = mouseSelectionState.selectionChanged;
    var tab = mouseSelectionState.tab;
    resetTerminalMouseSelection();
    if (event.button !== 0 || !selectionChanged || selectionState.active) {
      return;
    }
    if (!tab || tab.closed || !tab.terminal || tab !== app.activeTab) {
      return;
    }
    var text = '';
    try {
      text = tab.terminal.getSelection() || '';
    } catch (error) {
      text = '';
    }
    if (!text) {
      return;
    }
    copyTerminalSelectionText(tab, text, { focusTerminal: true });
  }

  function handleSelectionPointerDown(event) {
    if (!selectionState.active) {
      return;
    }
    if (event.pointerType === 'mouse' && event.button !== 0) {
      return;
    }
    var tab = selectionState.tab || app.activeTab;
    if (!tab || tab.closed || !tab.terminal || tab !== app.activeTab) {
      return;
    }
    var cell = getTerminalCellFromPoint(tab, event.clientX, event.clientY);
    if (!cell) {
      return;
    }
    if (event.cancelable) {
      event.preventDefault();
    }
    stopSelectionAutoScroll();
    selectionState.pointerId = event.pointerId;
    selectionState.pointerX = event.clientX;
    selectionState.pointerY = event.clientY;
    selectionState.anchor = cell;
    selectionState.current = cell;
    selectTerminalRange(tab, cell, cell);
  }

  function handleSelectionPointerMove(event) {
    if (!selectionState.active || selectionState.pointerId === null || event.pointerId !== selectionState.pointerId) {
      return;
    }
    var tab = selectionState.tab;
    if (!tab || tab.closed || !tab.terminal || tab !== app.activeTab || !selectionState.anchor) {
      return;
    }
    if (event.cancelable) {
      event.preventDefault();
    }
    selectionState.pointerX = event.clientX;
    selectionState.pointerY = event.clientY;
    if (!setSelectionCurrentFromPoint(tab, event.clientX, event.clientY)) {
      return;
    }
    if (getSelectionAutoScrollConfig(tab, event.clientY)) {
      scheduleSelectionAutoScroll();
    } else {
      stopSelectionAutoScroll();
    }
  }

  function handleSelectionPointerEnd(event) {
    if (selectionState.pointerId === null || event.pointerId !== selectionState.pointerId) {
      return;
    }
    selectionState.pointerId = null;
    stopSelectionAutoScroll();
  }

  // ===== 移动端标题栏折叠 =====

  // 窄屏或触屏设备（含横屏手机）启用移动端交互，桌面设备始终保持展开。
  var mobileHeaderQuery = window.matchMedia ? window.matchMedia('(max-width: 900px), (pointer: coarse)') : null;
  var headerHidden = false;

  function isMobileTerminalLayout() {
    return mobileHeaderQuery ? mobileHeaderQuery.matches : window.innerWidth <= 900;
  }

  // 仅在宽度变化（旋转、分屏、缩放）时刷新短边缓存，避免输入法弹出压缩高度导致字号跳动。
  var fontViewportWidth = window.innerWidth;
  var fontViewportShortSide = Math.min(window.innerWidth, window.innerHeight);
  function getTerminalViewportShortSide() {
    if (window.innerWidth !== fontViewportWidth) {
      fontViewportWidth = window.innerWidth;
      fontViewportShortSide = Math.min(window.innerWidth, window.innerHeight);
    }
    return fontViewportShortSide;
  }

  function getTerminalFontSize() {
    if (!isMobileTerminalLayout()) {
      return DESKTOP_FONT_SIZE;
    }
    var shortSide = getTerminalViewportShortSide();
    var progress = Math.max(0, Math.min(1, (shortSide - TABLET_FONT_RAMP_START) / (TABLET_FONT_RAMP_END - TABLET_FONT_RAMP_START)));
    var size = MOBILE_FONT_SIZE + progress * (TABLET_FONT_SIZE_MAX - MOBILE_FONT_SIZE);
    return Math.round(size * 2) / 2;
  }

  // 根据当前视口/设备模拟状态同步已有终端的字体、回滚缓冲与光标闪烁设置。
  function applyTerminalResponsiveOptions() {
    var mobile = isMobileTerminalLayout();
    // 从移动端布局切回桌面端时恢复展开状态，避免标题栏一直隐藏。
    if (!mobile && headerHidden) {
      setTerminalHeaderHidden(false);
    }
    var targetFontSize = getTerminalFontSize();
    var targetScrollback = mobile ? MOBILE_SCROLLBACK : DESKTOP_SCROLLBACK;
    var targetCursorBlink = !mobile;
    var changed = false;
    app.tabs.forEach(function (tab) {
      if (!tab || tab.closed || !tab.terminal) {
        return;
      }
      try {
        if (tab.terminal.options.fontSize !== targetFontSize) {
          tab.terminal.options.fontSize = targetFontSize;
          changed = true;
        }
        if (tab.terminal.options.scrollback !== targetScrollback) {
          tab.terminal.options.scrollback = targetScrollback;
        }
        if (tab.terminal.options.cursorBlink !== targetCursorBlink) {
          tab.terminal.options.cursorBlink = targetCursorBlink;
          changed = true;
        }
      } catch (error) {
        // 终端已销毁时忽略设置更新。
      }
    });
    if (changed) {
      scheduleFit();
      if (app.activeTab && app.activeTab.terminal) {
        try {
          app.activeTab.terminal.refresh(0, app.activeTab.terminal.rows - 1);
        } catch (error) {
          // 忽略刷新异常。
        }
      }
    }
  }

  function setTerminalHeaderHidden(hidden) {
    var shouldHide = Boolean(hidden) && isMobileTerminalLayout();
    if (headerHidden === shouldHide) {
      return;
    }
    headerHidden = shouldHide;
    if (els.page) {
      els.page.classList.toggle('is-header-hidden', shouldHide);
    }
    // 标题栏过渡结束后统一适配一次，避免在动画中间尺寸上计算行列并丢失底部锚点。
    fitNotBefore = Date.now() + 230;
    scheduleFit();
  }

  // 终端上的触摸监听仅用于滚动期间暂缓输出，不再根据终端滚动自动折叠或展开标题栏。
  if (els.panesEl) {
    var terminalTouchStartX = null;
    var terminalTouchStartY = null;
    var finishTerminalTouchScroll = function () {
      terminalTouchStartX = null;
      terminalTouchStartY = null;
      if (activeTouchScrolling) {
        activeTouchScrolling = false;
        resumeTerminalOutputAfterScroll();
      }
    };
    els.panesEl.addEventListener('touchstart', function (event) {
      terminalTouchStartX = null;
      terminalTouchStartY = null;
      if (selectionState.active) {
        activeTouchScrolling = false;
        return;
      }
      if (!isMobileTerminalLayout() || event.touches.length !== 1) {
        activeTouchScrolling = false;
        return;
      }
      var touch = event.touches[0];
      terminalTouchStartX = touch.clientX;
      terminalTouchStartY = touch.clientY;
      var viewport = app.activeTab && app.activeTab.paneEl ? app.activeTab.paneEl.querySelector('.xterm-viewport') : null;
      activeTouchScrolling = Boolean(viewport && viewport.scrollHeight > viewport.clientHeight + 1);
    }, { passive: true });
    // 记录用户主动滚动终端的手势，供视口高度过渡期间判断是否应保留历史浏览位置。
    // 触摸需超过少量位移阈值，避免点击聚焦时的抖动被误判为滚动。
    els.panesEl.addEventListener('touchmove', function (event) {
      if (selectionState.active || event.touches.length !== 1 || terminalTouchStartX === null || terminalTouchStartY === null) {
        return;
      }
      var touch = event.touches[0];
      if (Math.abs(touch.clientY - terminalTouchStartY) < 6 && Math.abs(touch.clientX - terminalTouchStartX) < 6) {
        return;
      }
      markViewportUserScroll();
    }, { passive: true });
    els.panesEl.addEventListener('wheel', markViewportUserScroll, { passive: true });
    els.panesEl.addEventListener('scroll', handleTerminalViewportScroll, true);
    els.panesEl.addEventListener('touchend', finishTerminalTouchScroll, { passive: true });
    els.panesEl.addEventListener('touchcancel', finishTerminalTouchScroll, { passive: true });
  }

  // 标签栏纵向手势：上滑折叠标题栏，下滑展开标题栏；横向滑动标签不受影响。
  if (els.tabbar) {
    var tabbarTouchStartY = null;
    var tabbarTouchStartX = null;
    var tabbarGestureAxis = null;
    var resetTabbarTouch = function () {
      tabbarTouchStartY = null;
      tabbarTouchStartX = null;
      tabbarGestureAxis = null;
    };
    els.tabbar.addEventListener('touchstart', function (event) {
      if (!isMobileTerminalLayout() || event.touches.length !== 1) {
        resetTabbarTouch();
        return;
      }
      var target = event.target;
      if (target && target.closest && target.closest('.terminal-tab-menu-panel')) {
        resetTabbarTouch();
        return;
      }
      tabbarTouchStartY = event.touches[0].clientY;
      tabbarTouchStartX = event.touches[0].clientX;
      tabbarGestureAxis = null;
    }, { passive: true });
    els.tabbar.addEventListener('touchmove', function (event) {
      if (!isMobileTerminalLayout() || event.touches.length !== 1 || tabbarTouchStartY === null) {
        return;
      }
      var currentY = event.touches[0].clientY;
      var currentX = event.touches[0].clientX;
      var deltaY = currentY - tabbarTouchStartY;
      var deltaX = currentX - tabbarTouchStartX;
      if (tabbarGestureAxis === null) {
        var absY = Math.abs(deltaY);
        var absX = Math.abs(deltaX);
        if (absY < 8 && absX < 8) {
          return;
        }
        if (absX >= absY * 1.2) {
          // 判定为横向滚动标签，不再响应本次手势的折叠/展开。
          tabbarGestureAxis = 'horizontal';
          return;
        }
        if (absY >= absX * 1.2) {
          tabbarGestureAxis = 'vertical';
        } else {
          return;
        }
      }
      if (tabbarGestureAxis !== 'vertical') {
        return;
      }
      if (deltaY <= -32) {
        resetTabbarTouch();
        if (!headerHidden) {
          setTerminalHeaderHidden(true);
        }
      } else if (deltaY >= 32) {
        resetTabbarTouch();
        if (headerHidden) {
          setTerminalHeaderHidden(false);
        }
      }
    }, { passive: true });
    els.tabbar.addEventListener('touchend', resetTabbarTouch, { passive: true });
    els.tabbar.addEventListener('touchcancel', resetTabbarTouch, { passive: true });
  }

  if (mobileHeaderQuery) {
    var handleMobileHeaderChange = function () {
      resetTerminalMouseSelection();
      if (selectionState.active) {
        exitSelectionMode(true);
      }
      applyTerminalResponsiveOptions();
      if (!isMobileTerminalLayout()) {
        setTerminalHeaderHidden(false);
      }
    };
    if (typeof mobileHeaderQuery.addEventListener === 'function') {
      mobileHeaderQuery.addEventListener('change', handleMobileHeaderChange);
    } else if (typeof mobileHeaderQuery.addListener === 'function') {
      mobileHeaderQuery.addListener(handleMobileHeaderChange);
    }
  }

  // ===== 事件绑定 =====

  if (els.tabsPrevButton) {
    els.tabsPrevButton.addEventListener('click', function () {
      scrollTabsByPage(-1);
    });
  }
  if (els.tabsNextButton) {
    els.tabsNextButton.addEventListener('click', function () {
      scrollTabsByPage(1);
    });
  }
  if (els.tabsBar) {
    els.tabsBar.addEventListener('scroll', updateTabScrollControls, { passive: true });
    // 鼠标位于标签栏上时，将上下滚轮转换为横向滚动，便于在大量标签间切换。
    els.tabsBar.addEventListener('wheel', function (event) {
      if (event.ctrlKey || !els.tabsBar) {
        return;
      }
      var maxScroll = els.tabsBar.scrollWidth - els.tabsBar.clientWidth;
      if (maxScroll <= 1) {
        return;
      }
      var horizontal = Math.abs(event.deltaX) > Math.abs(event.deltaY);
      var delta = horizontal ? event.deltaX : event.deltaY;
      if (event.deltaMode === 1) {
        delta *= 32;
      } else if (event.deltaMode === 2) {
        delta *= els.tabsBar.clientWidth;
      }
      if (!delta) {
        return;
      }
      if (!horizontal) {
        event.preventDefault();
        els.tabsBar.scrollLeft += delta;
      }
    }, { passive: false });
  }
  if (els.tabMenuButton) {
    els.tabMenuButton.addEventListener('click', function (event) {
      event.stopPropagation();
      setTabMenuOpen(els.tabMenuPanel ? els.tabMenuPanel.hidden : false);
    });
  }
  document.addEventListener('click', function (event) {
    if (els.tabMenu && !els.tabMenu.contains(event.target)) {
      setTabMenuOpen(false);
    }
  });
  document.addEventListener('keydown', function (event) {
    if (event.key === 'Escape' && els.tabMenuPanel && !els.tabMenuPanel.hidden) {
      setTabMenuOpen(false);
      if (els.tabMenuButton) {
        els.tabMenuButton.focus();
      }
    }
  });
  if (els.specialKeysBar) {
    Array.prototype.slice.call(els.specialKeysBar.querySelectorAll('.terminal-special-key')).forEach(function (button) {
      var handledAt = 0;
      var trigger = function (event) {
        if (event && event.cancelable) {
          event.preventDefault();
        }
        handledAt = Date.now();
        var modifier = button.getAttribute('data-modifier');
        var key = button.getAttribute('data-key');
        dispatchSpecialKey(key, modifier);
      };
      button.addEventListener('pointerdown', function (event) {
        if (event.pointerType === 'mouse' && event.button !== 0) {
          return;
        }
        trigger(event);
      });
      button.addEventListener('click', function (event) {
        if (Date.now() - handledAt < 500) {
          return;
        }
        trigger(event);
      });
    });
  }
  updateSpecialKeyUI();
  if (els.copyToggle) {
    els.copyToggle.addEventListener('click', function () {
      if (selectionState.active) {
        exitSelectionMode(true);
      } else {
        enterSelectionMode();
      }
    });
  }
  if (els.pasteButton) {
    els.pasteButton.addEventListener('click', function () {
      pasteFromClipboard();
    });
  }
  if (els.selectionAllButton) {
    els.selectionAllButton.addEventListener('click', function () {
      var tab = selectionState.tab || app.activeTab;
      if (!selectionState.active || !tab || tab.closed || !tab.terminal) {
        return;
      }
      try {
        tab.terminal.selectAll();
      } catch (error) {
        // 终端已销毁时忽略全选异常。
      }
      if (selectionToolbarTimer !== null) {
        window.clearTimeout(selectionToolbarTimer);
        selectionToolbarTimer = null;
      }
      updateSelectionToolbar();
    });
  }
  if (els.selectionCopyButton) {
    els.selectionCopyButton.addEventListener('click', copySelectedTerminalText);
  }
  if (els.selectionCancelButton) {
    els.selectionCancelButton.addEventListener('click', function () {
      exitSelectionMode(true);
    });
  }
  if (els.pasteInput) {
    els.pasteInput.addEventListener('input', function () {
      if (els.pasteSendButton) {
        els.pasteSendButton.disabled = !els.pasteInput.value;
      }
    });
  }
  if (els.pasteSendButton) {
    els.pasteSendButton.addEventListener('click', confirmTerminalPasteDialog);
  }
  if (els.pasteCancelButton) {
    els.pasteCancelButton.addEventListener('click', closeTerminalPasteDialog);
  }
  if (els.pasteCloseButton) {
    els.pasteCloseButton.addEventListener('click', closeTerminalPasteDialog);
  }
  if (els.pasteDialog) {
    els.pasteDialog.addEventListener('click', function (event) {
      if (event.target === els.pasteDialog) {
        closeTerminalPasteDialog();
      }
    });
    els.pasteDialog.addEventListener('cancel', function (event) {
      event.preventDefault();
      closeTerminalPasteDialog();
    });
    els.pasteDialog.addEventListener('close', resetTerminalPasteDialog);
  }
  if (els.panesEl) {
    // 选择模式下 xterm 元素禁用 pointer-events，由外层容器统一接收指针拖动。
    els.panesEl.addEventListener('pointerdown', handleSelectionPointerDown, { passive: false });
    // 捕获阶段先于 xterm 自身的 contextmenu 处理，仅在可直接读取剪贴板时接管右键。
    els.panesEl.addEventListener('contextmenu', handleTerminalContextMenu, true);
    els.panesEl.addEventListener('selectstart', function (event) {
      if (selectionState.active) {
        event.preventDefault();
      }
    });
    window.addEventListener('pointermove', handleSelectionPointerMove, { passive: false });
    window.addEventListener('pointerup', handleSelectionPointerEnd, { passive: true });
    window.addEventListener('pointercancel', handleSelectionPointerEnd, { passive: true });
    // 捕获阶段记录真实鼠标按键按在终端屏幕内，冒泡阶段在 xterm 处理完 mouseup 后读取最终选区。
    window.addEventListener('pointerdown', handleTerminalMousePointerDown, true);
    window.addEventListener('pointercancel', handleTerminalMousePointerCancel, { passive: true });
    // 键盘或菜单键可能触发 contextmenu，按下任意键时先清理可能残留的右键状态。
    window.addEventListener('keydown', resetTerminalMouseContextMenu, true);
    window.addEventListener('mouseup', handleTerminalMouseUp);
    window.addEventListener('blur', resetTerminalMouseSelection);
    window.addEventListener('pagehide', resetTerminalMouseSelection);
    document.addEventListener('visibilitychange', function () {
      if (document.hidden) {
        resetTerminalMouseSelection();
      }
    });
  }
  if (els.syncButton) {
    els.syncButton.addEventListener('click', toggleSyncInput);
  }
  if (els.reconnectAllButton) {
    els.reconnectAllButton.addEventListener('click', reconnectAllTabs);
  }
  if (els.disconnectAllButton) {
    els.disconnectAllButton.addEventListener('click', disconnectAllTabs);
  }
  if (els.filesToggleButton) {
    els.filesToggleButton.addEventListener('click', function () {
      if (app.filesPanelOpen) {
        app.files.closeFilesPanel();
      } else {
        app.files.openFilesPanel();
      }
    });
  }
  if (els.filesCloseButton) {
    els.filesCloseButton.addEventListener('click', app.files.closeFilesPanel);
  }
  if (els.filesRefreshButton) {
    els.filesRefreshButton.addEventListener('click', app.files.refreshFiles);
  }
  if (els.filesListEl) {
    els.filesListEl.addEventListener('scroll', function () {
      app.files.loadMoreFilesIfNeeded();
    }, { passive: true });
  }
  if (els.filesUpButton) {
    els.filesUpButton.addEventListener('click', app.files.goToParentDirectory);
  }
  if (els.filesFollowButton) {
    els.filesFollowButton.addEventListener('click', app.files.followTerminalCwd);
  }
  if (els.filesUploadButton && els.filesUploadInput) {
    els.filesUploadButton.addEventListener('click', function () {
      if (app.activeTab && app.activeTab.connected) {
        els.filesUploadInput.click();
      }
    });
    els.filesUploadInput.addEventListener('change', function () {
      var tab = app.activeTab;
      var files = els.filesUploadInput.files;
      if (tab && files && files.length) {
        app.uploads.enqueueUploads(tab, files, tab.panelFollowCwd ? null : tab.browsePath);
      }
      els.filesUploadInput.value = '';
    });
  }
  if (els.transferClearButton) {
    els.transferClearButton.addEventListener('click', app.uploads.clearCompletedTransfers);
  }

  window.addEventListener('resize', function () {
    scheduleFit();
    updateTabScrollControls();
  });
  if (typeof ResizeObserver !== 'undefined' && els.panesEl) {
    new ResizeObserver(scheduleFit).observe(els.panesEl);
  }
  // 字体加载或缩放导致单元格尺寸变化后重新适配，避免行列与可视区错位。
  if (document.fonts && document.fonts.ready && typeof document.fonts.ready.then === 'function') {
    document.fonts.ready.then(scheduleFit);
  }
  window.addEventListener('beforeunload', function () {
    app.tabs.forEach(function (tab) {
      tab.manualClose = true;
      tab.autoReconnect = false;
      window.clearTimeout(tab.reconnectTimer);
      tab.reconnectTimer = null;
      closeSocket(tab);
    });
  });

  // ===== 初始化页面 =====

  tabMetaNodes.forEach(function (meta) {
    app.tabs.push(createTab(meta));
  });
  if (!app.tabs.length) {
    window.location.href = backUrl;
    return;
  }
  activateTab(app.tabs[0], false);
  updateSummary();
  updateSyncUI();
  app.tabs.forEach(function (tab) {
    connectTab(tab);
  });
})(window);
