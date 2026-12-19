'use strict';
'require view';
'require fs';
'require uci';
'require rpc';
'require poll';
'require ui';

const INIT = '/etc/init.d/wg-node';
const CONF = '/etc/wg-node/config.json';
const DEFAULT_LISTEN = '0.0.0.0:7099';

const callLogRead = rpc.declare({
	object: 'log',
	method: 'read',
	params: [ 'lines', 'stream', 'oneshot' ],
	expect: { log: [] }
});

// 用 luci-rpc 列出网络设备，避免在 ACL 里放开 /sys 下的大量符号链接路径。
const callNetworkDevices = rpc.declare({
	object: 'luci-rpc',
	method: 'getNetworkDevices',
	expect: { '': {} }
});

const BADGE_CLASS = {
	green: 'label label-success',
	red: 'label label-danger',
	gray: 'label label-default'
};

function badge(text, color) {
	return E('span', { class: BADGE_CLASS[color] || BADGE_CLASS.gray }, [ text ]);
}

// splitListen 把 "host:port" 拆成主机与端口，兼容 IPv6 方括号写法。
function splitListen(v) {
	let s = (v || DEFAULT_LISTEN).trim();
	let host = '0.0.0.0';
	let port = '7099';

	if (s.charAt(0) === '[') {
		const end = s.indexOf(']');
		if (end > 0) {
			host = s.slice(1, end);
			const rest = s.slice(end + 1);
			if (rest.charAt(0) === ':')
				port = rest.slice(1);
		}
	}
	else if (s.lastIndexOf(':') > 0) {
		host = s.slice(0, s.lastIndexOf(':'));
		port = s.slice(s.lastIndexOf(':') + 1);
	}
	else if (/^\d+$/.test(s)) {
		port = s;
	}

	return { host: host, port: port };
}

// joinListen 组装监听地址，IPv6 需要补方括号。
function joinListen(host, port) {
	host = (host || '').trim();
	if (host.indexOf(':') >= 0)
		return '[%s]:%s'.format(host, port);
	return '%s:%s'.format(host || '0.0.0.0', port);
}

function validHost(host) {
	host = (host || '').trim();
	if (host === '')
		return true;
	if (/^(\d{1,3}\.){3}\d{1,3}$/.test(host))
		return host.split('.').every(function(p) { return +p >= 0 && +p <= 255; });
	if (/^[0-9a-fA-F:]+$/.test(host))
		return host.indexOf(':') >= 0;
	return false;
}

function validPort(port) {
	const n = +port;
	return /^\d+$/.test(String(port)) && n >= 1 && n <= 65535;
}

function execOk(res) {
	return !res || typeof(res) !== 'object' || res.code == null || res.code === 0;
}

function execErr(res) {
	if (!res || typeof(res) !== 'object')
		return _('命令执行失败');
	return (res.stderr || res.stdout || _('退出码 %d').format(res.code)).trim();
}

function statOk(path) {
	return fs.stat(path).then(function() { return true; }).catch(function() { return false; });
}

return view.extend({
	load: function() {
		return Promise.all([
			uci.load('wg-node').catch(function() { }),
			fs.read(CONF).catch(function() { return ''; })
		]);
	},

	render: function(data) {
		const self = this;
		const config = (function() {
			try { return JSON.parse(data[1] || '{}'); }
			catch (e) { return {}; }
		})();

		const sec = uci.sections('wg-node')[0] || {};
		const parts = splitListen(sec.listen || (config.server && config.server.listen) || DEFAULT_LISTEN);

		const statusBadge = E('span', {}, [ badge(_('检测中'), 'gray') ]);
		const autostartBadge = E('span', {}, [ badge(_('检测中'), 'gray') ]);

		const refreshStatus = function() {
			return Promise.all([
				fs.exec(INIT, [ 'running' ]).then(function(res) {
					return execOk(res);
				}).catch(function() { return false; }),
				statOk('/etc/rc.d/S95wg-node')
			]).then(function(r) {
				statusBadge.replaceChildren(badge(r[0] ? _('运行中') : _('已停止'), r[0] ? 'green' : 'red'));
				autostartBadge.replaceChildren(badge(r[1] ? _('已启用') : _('未启用'), r[1] ? 'green' : 'gray'));
			});
		};

		const notify = function(msg, type) {
			ui.addNotification(null, E('p', {}, [ msg ]), type || 'info');
		};

		// 执行 start/stop/restart/enable/disable，完成后刷新状态。
		const action = function(name, title) {
			return fs.exec(INIT, [ name ]).then(function(res) {
				if (!execOk(res))
					throw new Error(execErr(res));
				notify(title + _('成功'), 'success');
			}).catch(function(e) {
				notify(title + _('失败：') + (e.message || e), 'danger');
			}).then(refreshStatus);
		};

		const btn = function(text, name, style) {
			const b = E('button', {
				class: 'cbi-button cbi-button-' + (style || 'apply'),
				click: ui.createHandlerFn(self, function() {
					return action(name, text);
				})
			}, [ text ]);
			return b;
		};

		// ---- 服务状态 ----
		const statusSection = E('fieldset', { class: 'cbi-section' }, [
			E('legend', {}, [ _('服务状态') ]),
			E('div', { class: 'cbi-value' }, [
				E('label', { class: 'cbi-value-title' }, [ _('运行状态') ]),
				E('div', { class: 'cbi-value-field' }, [ statusBadge ])
			]),
			E('div', { class: 'cbi-value' }, [
				E('label', { class: 'cbi-value-title' }, [ _('开机自启') ]),
				E('div', { class: 'cbi-value-field' }, [ autostartBadge ])
			]),
			E('div', { class: 'cbi-value' }, [
				E('label', { class: 'cbi-value-title' }, [ _('操作') ]),
				E('div', { class: 'cbi-value-field' }, [
					btn(_('启动'), 'start'), ' ',
					btn(_('停止'), 'stop', 'reset'), ' ',
					btn(_('重启'), 'restart'), ' ',
					btn(_('启用自启'), 'enable'), ' ',
					btn(_('禁用自启'), 'disable', 'reset')
				])
			])
		]);

		// ---- 监听地址与端口 ----
		const hostInput = E('input', {
			type: 'text',
			class: 'cbi-input-text',
			placeholder: '0.0.0.0',
			value: parts.host,
			style: 'width: 12em'
		});
		const portInput = E('input', {
			type: 'text',
			class: 'cbi-input-text',
			placeholder: '7099',
			value: parts.port,
			style: 'width: 6em'
		});

		const saveListen = ui.createHandlerFn(self, function() {
			const host = hostInput.value.trim();
			const port = portInput.value.trim();

			if (!validHost(host)) {
				notify(_('监听地址不合法：%s').format(host), 'danger');
				return;
			}
			if (!validPort(port)) {
				notify(_('端口不合法：%s（应为 1-65535）').format(port), 'danger');
				return;
			}

			const value = joinListen(host, port);

			return uci.load('wg-node').then(function() {
				const s = uci.sections('wg-node')[0];
				const name = s ? s['.name'] : uci.add('wg-node', 'wg-node');
				uci.set('wg-node', name, 'listen', value);
				return uci.save();
			}).then(function() {
				return uci.commit('wg-node');
			}).then(function() {
				return fs.exec(INIT, [ 'restart' ]);
			}).then(function(res) {
				if (!execOk(res))
					throw new Error(execErr(res));
				notify(_('监听地址已保存为 %s，服务已重启').format(value), 'success');
				return refreshStatus();
			}).catch(function(e) {
				notify(_('保存失败：') + (e.message || e), 'danger');
			});
		});

		const listenSection = E('fieldset', { class: 'cbi-section' }, [
			E('legend', {}, [ _('监听设置') ]),
			E('div', { class: 'cbi-value' }, [
				E('label', { class: 'cbi-value-title' }, [ _('监听地址') ]),
				E('div', { class: 'cbi-value-field' }, [
					hostInput, ' : ', portInput, ' ',
					E('button', { class: 'cbi-button cbi-button-apply', click: saveListen }, [ _('保存并重启') ]),
					E('div', { class: 'cbi-value-description' }, [
						_('默认 0.0.0.0:7099。修改端口后请同步放行防火墙，并更新面板跳转地址。')
					])
				])
			])
		]);

		// ---- 打开面板 ----
		const panelUrlInput = E('input', {
			type: 'text',
			class: 'cbi-input-text',
			readonly: 'readonly',
			style: 'width: 100%'
		});
		const panelLink = E('a', {
			class: 'cbi-button cbi-button-apply',
			target: '_blank',
			rel: 'noopener'
		}, [ _('打开面板') ]);

		const updatePanel = function() {
			const token = (config.server && config.server.token) || '';
			const port = portInput.value.trim() || parts.port;
			let host = window.location.hostname || '127.0.0.1';
			if (host.indexOf(':') >= 0)
				host = '[%s]'.format(host);

			if (!token) {
				panelUrlInput.value = _('未读取到访问令牌，请确认服务已启动');
				panelLink.removeAttribute('href');
				return;
			}

			const scheme = (config.server && config.server.tls && config.server.tls.enabled) ? 'https' : 'http';
			const url = '%s://%s:%s/#token=%s'.format(scheme, host, port, encodeURIComponent(token));
			panelUrlInput.value = url;
			panelLink.href = url;
		};

		const copyPanel = ui.createHandlerFn(self, function() {
			const text = panelUrlInput.value;
			const done = function() { notify(_('跳转链接已复制，打开后自动登录'), 'success'); };
			const fail = function() {
				panelUrlInput.focus();
				panelUrlInput.select();
				notify(_('复制失败，请手动复制选中的链接'), 'warning');
			};

			if (navigator.clipboard && window.isSecureContext)
				return navigator.clipboard.writeText(text).then(done).catch(fail);

			panelUrlInput.focus();
			panelUrlInput.select();
			try {
				if (document.execCommand('copy'))
					return done();
			} catch (e) { /* 忽略 */ }
			return fail();
		});

		const panelSection = E('fieldset', { class: 'cbi-section' }, [
			E('legend', {}, [ _('打开管理面板') ]),
			E('div', { class: 'cbi-value' }, [
				E('label', { class: 'cbi-value-title' }, [ _('免密跳转') ]),
				E('div', { class: 'cbi-value-field' }, [
					panelLink, ' ',
					E('button', { class: 'cbi-button cbi-button-action', click: copyPanel }, [ _('复制链接') ]),
					E('div', { class: 'cbi-value-description' }, [
						_('链接携带访问令牌，通过地址片段传递（不会写入服务端日志），打开后自动登录。请勿外传。')
					])
				])
			]),
			E('div', { class: 'cbi-value' }, [
				E('label', { class: 'cbi-value-title' }, [ _('链接') ]),
				E('div', { class: 'cbi-value-field' }, [ panelUrlInput ])
			])
		]);

		// ---- 实例概览 ----
		const instanceBox = E('div', {}, [ E('em', {}, [ _('加载中…') ]) ]);

		const refreshInstances = function() {
			return Promise.all([
				fs.read(CONF).catch(function() { return ''; }),
				callNetworkDevices().catch(function() { return {}; })
			]).then(function(r) {
				let cfg = {};
				try { cfg = JSON.parse(r[0] || '{}'); }
				catch (e) { cfg = {}; }

				const devs = r[1] || {};
				config.instances = cfg.instances || [];
				config.server = cfg.server || config.server;
				updatePanel();

				const list = config.instances;
				if (!list.length) {
					instanceBox.replaceChildren(E('em', {}, [ _('暂无实例，请先在 wg-node 面板中创建。') ]));
					return;
				}

				const rows = list.map(function(inst) {
					return E('tr', { class: 'tr' }, [
						E('td', { class: 'td' }, [ E('strong', {}, [ inst.name ]) ]),
						E('td', { class: 'td' }, [ inst.role === 'client' ? _('客户端') : _('服务端') ]),
						E('td', { class: 'td' }, [ inst.enabled ? badge(_('是'), 'green') : badge(_('否'), 'gray') ]),
						E('td', { class: 'td' }, [ inst.listen_port ? String(inst.listen_port) : '—' ]),
						E('td', { class: 'td' }, [ String((inst.clients || []).length) ]),
						E('td', { class: 'td' }, [ devs[inst.name] ? badge(_('存在'), 'green') : badge(_('未创建'), 'gray') ])
					]);
				});

				instanceBox.replaceChildren(E('table', { class: 'table' }, [
					E('tr', { class: 'tr table-titles' }, [
						E('th', { class: 'th' }, [ _('实例') ]),
						E('th', { class: 'th' }, [ _('角色') ]),
						E('th', { class: 'th' }, [ _('启用') ]),
						E('th', { class: 'th' }, [ _('监听端口') ]),
						E('th', { class: 'th' }, [ _('客户端') ]),
						E('th', { class: 'th' }, [ _('接口') ])
					])
				].concat(rows)));
			}).catch(function(e) {
				instanceBox.replaceChildren(E('em', {}, [ _('读取配置失败：') + (e.message || e) ]));
			});
		};

		const instanceSection = E('fieldset', { class: 'cbi-section' }, [
			E('legend', {}, [ _('实例概览') ]),
			instanceBox,
			E('div', { class: 'cbi-section-actions' }, [
				E('button', {
					class: 'cbi-button cbi-button-neutral',
					click: ui.createHandlerFn(self, refreshInstances)
				}, [ _('刷新') ])
			])
		]);

		// ---- 依赖自检 ----
		const depBadge = function(ok, name) {
			return E('div', { class: 'cbi-value' }, [
				E('label', { class: 'cbi-value-title' }, [ name ]),
				E('div', { class: 'cbi-value-field' }, [ ok ? badge(_('正常'), 'green') : badge(_('缺失'), 'red') ])
			]);
		};
		const depBox = E('div', {}, [ E('em', {}, [ _('检测中…') ]) ]);

		const refreshDeps = function() {
			return Promise.all([
				statOk('/usr/sbin/nft').then(function(ok) { return ok || statOk('/sbin/nft'); }),
				statOk('/sys/module/wireguard'),
				statOk('/sbin/fw4')
			]).then(function(r) {
				depBox.replaceChildren(
					depBadge(r[0], 'nftables'),
					depBadge(r[1], 'WireGuard'),
					depBadge(r[2], 'fw4')
				);
			});
		};

		const depSection = E('fieldset', { class: 'cbi-section' }, [
			E('legend', {}, [ _('依赖自检') ]),
			depBox,
			E('div', { class: 'cbi-section-actions' }, [
				E('button', {
					class: 'cbi-button cbi-button-neutral',
					click: ui.createHandlerFn(self, refreshDeps)
				}, [ _('重新检测') ])
			])
		]);

		// ---- 服务日志 ----
		const logBox = E('pre', {
			style: 'max-height: 24em; overflow: auto; white-space: pre-wrap; word-break: break-all;'
		}, [ _('加载中…') ]);

		const refreshLog = function() {
			return callLogRead(1000, false, true).then(function(res) {
				const lines = (res.log || []).filter(function(l) {
					return l.indexOf('wg-node') >= 0;
				}).slice(-200);

				logBox.replaceChildren(lines.length ? lines.join('\n') : _('暂无 wg-node 日志'));
			}).catch(function(e) {
				logBox.replaceChildren(_('读取日志失败：') + (e.message || e));
			});
		};

		const logSection = E('fieldset', { class: 'cbi-section' }, [
			E('legend', {}, [ _('服务日志') ]),
			logBox,
			E('div', { class: 'cbi-section-actions' }, [
				E('button', {
					class: 'cbi-button cbi-button-neutral',
					click: ui.createHandlerFn(self, refreshLog)
				}, [ _('刷新日志') ])
			])
		]);

		refreshStatus();
		refreshInstances();
		refreshDeps();
		refreshLog();
		updatePanel();

		poll.add(function() {
			return refreshStatus();
		}, 10);

		return E('div', { class: 'cbi-map' }, [
			E('h2', {}, [ 'wg-node' ]),
			E('div', { class: 'cbi-map-descr' }, [
				_('WireGuard 管理服务的运行控制、监听设置与免密跳转。更多实例与客户端操作请打开面板。')
			]),
			statusSection,
			listenSection,
			panelSection,
			instanceSection,
			depSection,
			logSection
		]);
	}
});


