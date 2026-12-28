(function (global) {
  'use strict';

  // 全局统一的确认/提示模态框，样式与导入导出等页面弹窗保持一致。
  // 使用队列串行展示多个调用，返回 Promise 以支持异步确认。
  var dialog = null;
  var titleEl = null;
  var messageEl = null;
  var cancelButton = null;
  var confirmButton = null;
  var closeButton = null;
  var activeResolve = null;
  var queue = [];

  function ensureDialog() {
    if (dialog) {
      return;
    }
    dialog = document.createElement('dialog');
    dialog.id = 'global-confirm-dialog';
    dialog.className = 'modal confirm-modal';
    dialog.setAttribute('aria-labelledby', 'global-confirm-title');

    var body = document.createElement('div');
    body.className = 'modal-body';

    var top = document.createElement('div');
    top.className = 'modal-top';

    var head = document.createElement('div');
    head.className = 'modal-head';
    titleEl = document.createElement('h2');
    titleEl.id = 'global-confirm-title';
    head.appendChild(titleEl);
    closeButton = document.createElement('button');
    closeButton.type = 'button';
    closeButton.className = 'modal-close';
    closeButton.setAttribute('aria-label', '关闭');
    closeButton.textContent = '×';
    head.appendChild(closeButton);
    top.appendChild(head);
    body.appendChild(top);

    var content = document.createElement('div');
    content.className = 'modal-content';
    messageEl = document.createElement('p');
    messageEl.className = 'confirm-message';
    content.appendChild(messageEl);
    body.appendChild(content);

    var actions = document.createElement('div');
    actions.className = 'modal-actions';
    cancelButton = document.createElement('button');
    cancelButton.type = 'button';
    cancelButton.className = 'btn btn-secondary';
    cancelButton.textContent = '取消';
    actions.appendChild(cancelButton);
    confirmButton = document.createElement('button');
    confirmButton.type = 'button';
    confirmButton.className = 'btn btn-primary';
    confirmButton.textContent = '确定';
    actions.appendChild(confirmButton);
    body.appendChild(actions);

    dialog.appendChild(body);
    document.body.appendChild(dialog);

    closeButton.addEventListener('click', function () {
      settle(false);
    });
    cancelButton.addEventListener('click', function () {
      settle(false);
    });
    confirmButton.addEventListener('click', function () {
      settle(true);
    });
    dialog.addEventListener('cancel', function (event) {
      event.preventDefault();
      settle(false);
    });
    dialog.addEventListener('click', function (event) {
      if (event.target === dialog) {
        settle(false);
      }
    });
  }

  function showNext() {
    if (activeResolve) {
      return;
    }
    ensureDialog();
    var item = queue.shift();
    if (!item) {
      return;
    }
    var options = item.options || {};
    titleEl.textContent = options.title || '确认操作';
    messageEl.textContent = options.message || '';
    messageEl.hidden = !options.message;
    cancelButton.hidden = options.mode === 'alert';
    confirmButton.textContent = options.confirmText || '确定';
    confirmButton.className = options.danger ? 'btn btn-danger' : 'btn btn-primary';
    activeResolve = item.resolve;
    dialog.showModal();
  }

  function settle(result) {
    if (!activeResolve) {
      return;
    }
    var resolve = activeResolve;
    activeResolve = null;
    if (dialog && dialog.open) {
      dialog.close();
    }
    resolve(result);
    if (queue.length) {
      window.setTimeout(showNext, 0);
    }
  }

  function enqueue(options) {
    return new Promise(function (resolve) {
      queue.push({ options: options, resolve: resolve });
      if (!activeResolve && !(dialog && dialog.open)) {
        showNext();
      }
    });
  }

  function confirm(options) {
    var opts = typeof options === 'string' ? { message: options } : (options || {});
    opts.mode = 'confirm';
    return enqueue(opts);
  }

  function alert(options) {
    var opts = typeof options === 'string' ? { message: options } : (options || {});
    opts.mode = 'alert';
    if (!opts.title) {
      opts.title = '提示';
    }
    return enqueue(opts);
  }

  global.SSHConsoleModal = {
    confirm: confirm,
    alert: alert
  };
})(window);
