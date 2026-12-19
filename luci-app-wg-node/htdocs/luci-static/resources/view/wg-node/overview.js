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

// 与 luci-app-wgmanager 保持一致的展示风格：纯文本着色，不用 label 徽标。
function badge(text, color) {
	const colors = { green: '#2e7d32', red: '#c62828', gray: '#888', orange: '#b26a00' };
	return E('span', { style: 'color:' + (colors[color] || colors.gray) }, [ text ]);
}

function row(title, field, desc) {
	return E('div', { class: 'cbi-value' }, [
		E('label', { class: 'cbi-value-title' }, [ title ]),
		E('div', { class: 'cbi-value-field' }, [
			field,
			desc ? E('div', { class: 'cbi-value-description' }, [ desc ]) : ''
		])
	]);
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
		const listenNode = E('span', {}, [ joinListen(parts.host, parts.port) ]);
		let enabledFlag = sec.enabled !== '0';

		const refreshStatus = function() {
			return fs.exec(INIT, [ 'running' ]).then(function(res) {
				return execOk(res);
			}).catch(function() { return false; }).then(function(running) {
				if (!enabledFlag)
					statusBadge.replaceChildren(badge(_('已禁用'), 'gray'));
				else
					statusBadge.replaceChildren(badge(running ? _('运行中') : _('已停止'), running ? 'green' : 'red'));
			});
		};

		const notify = function(msg, type) {
			ui.addNotification(null, E('p', {}, [ msg ]), type || 'info');
		};

		const execInit = function(cmd) {
			return fs.exec(INIT, [ cmd ]).then(function(res) {
				if (!execOk(res))
					throw new Error(execErr(res));
			});
		};

		// ---- 服务控制：S95 常驻，是否启动只看 UCI enabled ----
		const enabledInput = E('input', { type: 'checkbox', checked: enabledFlag, style: 'margin-right: 6px' });

		const applyEnabled = ui.createHandlerFn(self, function() {
			const on = enabledInput.checked;
			return uci.load('wg-node').then(function() {
				const s = uci.sections('wg-node')[0];
				const name = s ? s['.name'] : uci.add('wg-node', 'wg-node');
				uci.set('wg-node', name, 'enabled', on ? '1' : '0');
				return uci.save().then(function() {
					return uci.commit('wg-node');
				});
			}).then(function() {
				enabledFlag = on;
				// 启用时 restart 拉起进程；禁用时 restart 的停止阶段会拆除接口与防火墙。
				return execInit('restart');
			}).then(function() {
				notify(on ? _('服务已启用') : _('服务已禁用'), 'success');
			}).catch(function(e) {
				notify(_('保存失败：') + (e.message || e), 'danger');
			}).then(refreshStatus).then(function() {
				return refreshLog();
			});
		});

		const restartBtn = E('button', {
			class: 'btn cbi-button cbi-button-apply',
			click: ui.createHandlerFn(self, function() {
				return execInit('restart').then(function() {
					notify(_('重启成功'), 'success');
				}).catch(function(e) {
					notify(_('重启失败：') + (e.message || e), 'danger');
				}).then(refreshStatus).then(function() {
					return refreshLog();
				});
			})
		}, [ _('重启') ]);

		// ---- 服务控制 ----
		const statusSection = E('div', { class: 'cbi-map' }, [
			row(_('启用服务'), E('label', {}, [
				enabledInput,
				_('开机启动 wg-node，保存后立即应用')
			]), _('禁用会停止服务、删除 wgn 接口并撤销防火墙；启用会恢复开机启动并重建接口。')),
			E('div', { class: 'cbi-page-actions' }, [
				E('button', {
					class: 'btn cbi-button cbi-button-apply',
					click: applyEnabled
				}, [ _('保存并应用') ]),
				restartBtn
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
				listenNode.textContent = value;
				return refreshStatus();
			}).catch(function(e) {
				notify(_('保存失败：') + (e.message || e), 'danger');
			});
		});

		const listenSection = E('div', { class: 'cbi-map' }, [
			row(_('监听地址'), E('div', {}, [
				hostInput, ' : ', portInput, ' ',
				E('button', { class: 'btn cbi-button cbi-button-apply', click: saveListen }, [ _('保存并重启') ])
			]), _('默认 0.0.0.0:7099。修改端口后请同步放行防火墙，并更新面板跳转地址。'))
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

		const panelSection = E('div', { class: 'cbi-map' }, [
			row(_('免密跳转'), E('div', {}, [
				panelLink, ' ',
				E('button', { class: 'btn cbi-button cbi-button-action', click: copyPanel }, [ _('复制链接') ])
			]), _('链接携带访问令牌，通过地址片段传递（不会写入服务端日志），打开后自动登录。请勿外传。')),
			row(_('链接'), panelUrlInput)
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

		const instanceSection = E('div', { class: 'cbi-map' }, [
			instanceBox,
			E('div', { class: 'cbi-page-actions' }, [
				E('button', {
					class: 'btn cbi-button',
					click: ui.createHandlerFn(self, refreshInstances)
				}, [ _('刷新实例') ])
			])
		]);

		// ---- 依赖自检：并入顶部状态区 ----
		const depLine = E('span', {}, [ _('检测中…') ]);

		const depItem = function(ok, name) {
			return E('span', { style: 'color:' + (ok ? '#2e7d32' : '#c62828') }, [
				name + (ok ? _(' 正常') : _(' 缺失'))
			]);
		};

		const refreshDeps = function() {
			return Promise.all([
				statOk('/usr/sbin/nft').then(function(ok) { return ok || statOk('/sbin/nft'); }),
				statOk('/sys/module/wireguard'),
				statOk('/sbin/fw4')
			]).then(function(r) {
				depLine.replaceChildren(
					depItem(r[0], 'nftables'), ' · ',
					depItem(r[1], 'WireGuard'), ' · ',
					depItem(r[2], 'fw4')
				);
			});
		};

		// ---- 服务日志 ----
		const logBox = E('pre', {
			style: 'height: 18em; overflow: auto; white-space: pre-wrap; word-break: break-all; ' +
				'font-size: 12px; font-family: monospace; margin: 0; padding: 8px; ' +
				'color: var(--control-text, var(--bs-body-color, inherit)); ' +
				'background: var(--input-bg, var(--bs-body-bg, transparent)); ' +
				'border: 1px solid var(--control-border, var(--bs-border-color, #ddd)); ' +
				'border-radius: var(--radius-control, 4px);'
		}, [ _('加载中…') ]);

		// ubus log read 在部分固件返回 { msg, ... } 对象，这里统一取文本。
		const logText = function(l) {
			if (typeof(l) === 'string')
				return l;
			if (l && typeof(l) === 'object')
				return String(l.msg || '');
			return '';
		};

		const refreshLog = function() {
			return callLogRead(1000, false, true).then(function(res) {
				const lines = (res.log || []).map(logText).filter(function(l) {
					return l.indexOf('wg-node') >= 0;
				}).slice(-200);

				logBox.textContent = lines.length
					? lines.join('\n')
					: _('暂无 wg-node 日志；服务启动、重启或实例变更后会写入。');
			}).catch(function(e) {
				logBox.textContent = _('读取日志失败：') + (e.message || e);
			});
		};

		const logSection = E('div', { class: 'cbi-map' }, [
			logBox,
			E('div', { class: 'cbi-page-actions' }, [
				E('button', {
					class: 'btn cbi-button',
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
			if (document.hidden)
				return Promise.resolve();
			return Promise.all([ refreshStatus(), refreshDeps() ]);
		}, 10);

		return E('div', {}, [
			E('h2', {}, [ 'wg-node' ]),
			E('p', { style: 'color: var(--text-color, var(--bs-secondary-color, #666)); margin-bottom: 2px' }, [
				_('当前状态：'), statusBadge,
				' · ', _('监听：'), listenNode
			]),
			E('p', { style: 'color: var(--text-color, var(--bs-secondary-color, #666)); margin-bottom: 4px' }, [
				_('依赖：'), depLine
			]),
			E('h3', {}, [ _('服务控制') ]),
			statusSection,
			E('h3', {}, [ _('服务配置') ]),
			listenSection,
			panelSection,
			E('h3', {}, [ _('实例') ]),
			instanceSection,
			E('h3', {}, [ _('服务日志') ]),
			logSection
		]);
	}
});


