(function () {
  'use strict';

  // 浏览器后退或前进从往返缓存恢复页面时强制重新加载，确保显示最新界面。
  window.addEventListener('pageshow', function (event) {
    if (event.persisted) {
      window.location.reload();
    }
  });

  document.addEventListener('DOMContentLoaded', function () {
    // 账号下拉菜单：点击头像展开，点击页面其他位置或按 Esc 收起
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

    // 服务器列表与项目列表前端即时搜索
    var bindCardSearch = function (inputId, itemSelector, emptyId, countId, unitLabel, afterFilter) {
      var searchInput = document.getElementById(inputId);
      if (!searchInput) {
        return;
      }
      var items = Array.prototype.slice.call(document.querySelectorAll(itemSelector));
      var emptySearch = document.getElementById(emptyId);
      var countLabel = countId
        ? document.getElementById(countId)
        : document.querySelector('.count-label');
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
            ? '显示 ' + visible + ' / 共 ' + items.length + ' ' + unitLabel
            : '共 ' + items.length + ' ' + unitLabel;
        }
      };
      searchInput.addEventListener('input', applyFilter);
    };
    bindCardSearch('server-search', '#server-table tbody tr.server-row', 'server-empty-search', null, '台服务器', function () {
      // 分组内的服务器全部被搜索过滤时隐藏该分组标题。
      document.querySelectorAll('#server-table tbody.server-group').forEach(function (group) {
        var header = group.querySelector('tr.server-group-row');
        if (!header) {
          return;
        }
        header.hidden = !group.querySelector('tr.server-row:not([hidden])');
      });
    });
    bindCardSearch('project-search', '#project-grid .project-card', 'project-empty-search', 'project-count', '个项目');
  });
})();
