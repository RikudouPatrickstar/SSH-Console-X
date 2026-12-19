(function () {
  'use strict';

  document.addEventListener('DOMContentLoaded', function () {
    // 删除等危险操作前弹出确认提示
    document.querySelectorAll('form[data-confirm]').forEach(function (form) {
      form.addEventListener('submit', function (event) {
        var message = form.getAttribute('data-confirm') || '确定要执行此操作吗？';
        if (!window.confirm(message)) {
          event.preventDefault();
        }
      });
    });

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

    // 服务器表单根据认证方式切换密码与私钥面板
    var serverForm = document.getElementById('server-form');
    if (serverForm) {
      var panels = serverForm.querySelectorAll('[data-auth-panel]');
      var radios = serverForm.querySelectorAll('input[name="auth_type"]');
      var syncAuthPanels = function () {
        var selected = serverForm.querySelector('input[name="auth_type"]:checked');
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
    }

    // 服务器列表前端即时搜索
    var searchInput = document.getElementById('server-search');
    if (searchInput) {
      var rows = Array.prototype.slice.call(document.querySelectorAll('#server-table tbody tr.server-row'));
      var emptySearch = document.getElementById('server-empty-search');
      var countLabel = document.querySelector('.count-label');
      var applyFilter = function () {
        var keyword = searchInput.value.trim().toLowerCase();
        var visible = 0;
        rows.forEach(function (row) {
          var text = (row.getAttribute('data-search') || row.textContent || '').toLowerCase();
          var matched = keyword === '' || text.indexOf(keyword) !== -1;
          row.hidden = !matched;
          if (matched) {
            visible += 1;
          }
        });
        if (emptySearch) {
          emptySearch.hidden = visible !== 0;
        }
        if (countLabel) {
          countLabel.textContent = keyword
            ? '显示 ' + visible + ' / 共 ' + rows.length + ' 台服务器'
            : '共 ' + rows.length + ' 台服务器';
        }
      };
      searchInput.addEventListener('input', applyFilter);
    }
  });
})();
