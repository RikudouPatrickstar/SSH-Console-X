(function (global) {
  'use strict';

  var ns = global.SSHConsoleTerminal = global.SSHConsoleTerminal || {};

  // 目录与文件图标：内联 SVG，文件夹使用醒目的黄色，便于与普通文件区分。
  var FOLDER_ICON = '<svg viewBox="0 0 24 24" fill="none" xmlns="http://www.w3.org/2000/svg"><path d="M3.5 6.8c0-.9.7-1.6 1.6-1.6h4l1.8 1.9h7.9c.9 0 1.6.7 1.6 1.6v8.7c0 .9-.7 1.6-1.6 1.6H5.1c-.9 0-1.6-.7-1.6-1.6V6.8Z" fill="#fcd34d" stroke="#f59e0b" stroke-width="1.2" stroke-linejoin="round"/><path d="M3.5 9.7h17" stroke="#f59e0b" stroke-width="1.1" opacity=".65"/></svg>';
  var FILE_ICON = '<svg viewBox="0 0 24 24" fill="none" xmlns="http://www.w3.org/2000/svg"><path d="M6.2 4.2c0-.6.5-1.1 1.1-1.1h6.6l4.9 4.9v11.8c0 .6-.5 1.1-1.1 1.1H7.3c-.6 0-1.1-.5-1.1-1.1V4.2Z" fill="#f8fafc" stroke="#94a3b8" stroke-width="1.2" stroke-linejoin="round"/><path d="M13.9 3.4v4.6h4.7" stroke="#94a3b8" stroke-width="1.4" stroke-linejoin="round"/></svg>';

  function hasNewline(data) {
    return data.indexOf('\r') >= 0 || data.indexOf('\n') >= 0;
  }

  function sendJSON(tab, payload) {
    if (tab.socket && tab.socket.readyState === WebSocket.OPEN) {
      tab.socket.send(JSON.stringify(payload));
    }
  }

  // 终端输入时轻量续期登录会话，同一页面最多每 60 秒发起一次，忽略响应结果和网络错误，不阻塞输入发送。
  var SESSION_TOUCH_INTERVAL_MS = 60 * 1000;
  var lastSessionTouchAt = 0;

  function touchSessionIfNeeded() {
    var now = Date.now();
    if (now - lastSessionTouchAt < SESSION_TOUCH_INTERVAL_MS) {
      return;
    }
    // 先更新时间戳再发起请求，避免失败后连续重发。
    lastSessionTouchAt = now;
    fetch('/api/session/touch', { cache: 'no-store', credentials: 'same-origin' }).catch(function () {});
  }

  function sendInput(tab, data) {
    touchSessionIfNeeded();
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
    var units = ['KiB', 'MiB', 'GiB', 'TiB'];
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

  ns.utils = {
    FOLDER_ICON: FOLDER_ICON,
    FILE_ICON: FILE_ICON,
    hasNewline: hasNewline,
    sendJSON: sendJSON,
    sendInput: sendInput,
    buildURL: buildURL,
    requestJSON: requestJSON,
    formatSize: formatSize,
    formatTime: formatTime,
    joinRemotePath: joinRemotePath,
    parentRemotePath: parentRemotePath
  };
})(window);
