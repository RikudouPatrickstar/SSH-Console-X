(function () {
  'use strict';

  var page = document.getElementById('terminal-page');
  if (!page) {
    return;
  }

  var projectId = page.getAttribute('data-project-id') || '';
  var serverId = page.getAttribute('data-server-id') || '';
  var container = document.getElementById('terminal');
  var statusEl = document.getElementById('terminal-status');
  var statusText = statusEl ? statusEl.querySelector('.status-text') : null;
  var reconnectButton = document.getElementById('terminal-reconnect');
  var disconnectButton = document.getElementById('terminal-disconnect');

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

  var socket = null;
  var manualClose = false;
  var failed = false;
  var remoteClosed = false;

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

  function connect() {
    closeSocket();
    manualClose = false;
    failed = false;
    remoteClosed = false;
    setStatus('connecting', '正在连接…');

    var scheme = window.location.protocol === 'https:' ? 'wss:' : 'ws:';
    var url = scheme + '//' + window.location.host + '/ws/terminal?project=' + encodeURIComponent(projectId) + '&server=' + encodeURIComponent(serverId);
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
          fitAndResize();
          terminal.focus();
        } else if (message.type === 'error') {
          failed = true;
          setStatus('error', '连接失败');
          terminal.write('\r\n\x1b[31m连接失败：' + message.message + '\x1b[0m\r\n');
        } else if (message.type === 'closed') {
          remoteClosed = true;
          setStatus('closed', '已断开');
          terminal.write('\r\n\x1b[33m' + (message.message || '远程会话已结束') + '\x1b[0m\r\n');
        }
        return;
      }
      // 二进制帧为 SSH 终端输出
      terminal.write(new Uint8Array(event.data));
    };

    socket.onerror = function () {
      if (!failed) {
        failed = true;
        setStatus('error', '连接异常');
      }
    };

    socket.onclose = function () {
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

  // 将键盘输入发送到服务端
  terminal.onData(function (data) {
    sendJSON({ type: 'input', data: data });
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

  fitAddon.fit();
  terminal.focus();
  connect();
})();
