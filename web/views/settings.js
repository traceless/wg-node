import { card, field, modal, toast, el, pageHeader } from '../ui.js';

function switchRow(input, label, hint) {
	return el('div', { class: 'mb-3' }, [
		el('label', { class: 'form-check form-switch' }, [
			input,
			el('span', { class: 'form-check-label' }, [label]),
		]),
		hint ? el('div', { class: 'form-hint' }, [hint]) : null,
	]);
}

export default async function settingsView(ctx) {
	const { api, t, name, render, go } = ctx;
	if (!name) return el('div', { class: 'alert alert-warning' }, [t('缺少实例名', 'Missing instance name')]);
	const inst = await api.get('/instances/' + name);
	// 备注：仅用于展示，便于区分实例对应的业务
	const cDesc = el('input', { class: 'form-control', value: inst.description || '', placeholder: t('可选，例如：龙门老家', 'Optional, e.g. Longmen home') });

	// 客户端角色：编辑上游节点参数
	if (inst.role === 'client') {
		const p = inst.peer || {};
		const cEnabled = el('input', { class: 'form-check-input', type: 'checkbox' });
		cEnabled.checked = !!inst.enabled;
		const cAddr = el('input', { class: 'form-control wgn-mono', value: inst.address4 || '' });
		const cMtu = el('input', { class: 'form-control wgn-mono', value: String(inst.mtu || 1420) });
		const cPriv = el('input', { class: 'form-control wgn-mono', value: inst.private_key || '' });
		const cPub = el('input', { class: 'form-control wgn-mono', value: p.public_key || '' });
		const cPsk = el('input', { class: 'form-control wgn-mono', value: p.preshared_key || '' });
		const cEp = el('input', { class: 'form-control wgn-mono', value: p.endpoint || '', placeholder: 'host:port' });
		const cAllowed = el('input', { class: 'form-control wgn-mono', value: (p.allowed_ips || []).join(', ') });
		const cKa = el('input', { class: 'form-control wgn-mono', value: String(p.keepalive || 25) });
		const cUpstream = el('input', { class: 'form-check-input', type: 'checkbox' });
		cUpstream.checked = !!inst.allow_upstream;
		const cLanVia = el('input', { class: 'form-check-input', type: 'checkbox' });
		cLanVia.checked = !!inst.lan_via_tunnel;
		const cSubnets = el('input', { class: 'form-control wgn-mono', value: (inst.lan_subnets || []).join(', '), placeholder: '192.168.5.0/24' });
		const needLan = () => cLanVia.checked || cUpstream.checked;
		const lanExtra = el('div', { style: needLan() ? '' : 'display:none' }, [
			field(t('本机 LAN 网段', 'Local LAN subnets'), cSubnets, t('逗号分隔；留空自动检测 br-lan 等接口，旁路由形态检测不到时手工填写', 'Comma separated; auto-detected when empty; fill in manually on side-router setups')),
		]);
		[cLanVia, cUpstream].forEach(x => x.addEventListener('change', () => {
			lanExtra.style.display = needLan() ? '' : 'none';
		}));

		const saveBtn = el('button', { class: 'btn btn-primary' }, [t('保存', 'Save')]);
		saveBtn.addEventListener('click', async () => {
			saveBtn.disabled = true;
			try {
				await api.put('/instances/' + name, {
					enabled: cEnabled.checked,
					description: cDesc.value.trim(),
					allow_upstream: cUpstream.checked,
					lan_via_tunnel: cLanVia.checked,
					lan_snat: cLanVia.checked,
					lan_subnets: cSubnets.value.split(',').map(x => x.trim()).filter(Boolean),
					address4: cAddr.value.trim(),
					mtu: Number(cMtu.value.trim()) || 0,
					private_key: cPriv.value.trim(),
					peer: {
						public_key: cPub.value.trim(),
						preshared_key: cPsk.value.trim(),
						endpoint: cEp.value.trim(),
						allowed_ips: cAllowed.value.split(',').map(x => x.trim()).filter(Boolean),
						keepalive: Number(cKa.value.trim() || 0),
					},
				});
				toast(t('已保存并应用', 'Saved and applied'), 'success');
				render();
			} catch (e) {
				toast(e.message || String(e), 'danger');
			} finally {
				saveBtn.disabled = false;
			}
		});

		const delBtn = el('button', { class: 'btn btn-outline-danger' }, [t('删除实例', 'Delete instance')]);
		delBtn.addEventListener('click', async () => {
			if (!window.confirm(t('删除后不可恢复，确认删除？', 'Delete permanently?')))
				return;
			try {
				await api.del('/instances/' + name);
				go('#/');
			} catch (e) {
				toast(e.message || String(e), 'danger');
			}
		});

		return el('div', {}, [
			pageHeader({
				title: t('实例设置', 'Instance settings') + ' · ' + name + (inst.description ? ' · ' + inst.description : ''),
				back: { label: t('返回', 'Back'), onclick: () => go('#/overview') },
			}),
			card({
				title: t('客户端节点', 'Client node'),
				subtitle: t('路由模式：', 'Route mode: ') + (p.route_mode === 'default' ? t('全局接管', 'All traffic') : t('按 AllowedIPs 分流', 'Split by AllowedIPs')),
				body: [
					switchRow(cEnabled, t('启用', 'Enabled')),
					field(t('备注', 'Description'), cDesc, t('仅用于展示，不参与接口名与规则生成', 'Display only; not used in interface names or rules')),
					field(t('本机隧道地址', 'Tunnel address'), cAddr),
					field('MTU', cMtu),
					field(t('本机私钥', 'Private key'), cPriv),
					field(t('上级公钥', 'Upstream public key'), cPub),
					field(t('预共享密钥', 'Preshared key'), cPsk),
					field(t('上级 Endpoint', 'Upstream endpoint'), cEp,
						inst.kernel_endpoint
							? t('内核当前使用：' + inst.kernel_endpoint + '。填域名时，断线后会自动重新解析并更新', 'In use: ' + inst.kernel_endpoint + '. With a hostname, it is re-resolved and updated after disconnect')
							: t('支持域名；断线且解析结果变化时自动更新内核端点', 'Hostnames supported; kernel endpoint is refreshed after disconnect when the record changes')),
					field(t('AllowedIPs', 'AllowedIPs'), cAllowed, t('包含 0.0.0.0/0 时自动配置 fwmark 策略路由', 'Includes 0.0.0.0/0 enables policy routing')),
					field(t('保活间隔', 'Keepalive'), cKa),
					switchRow(cUpstream, t('允许上级访问本机与内网(SNAT)', 'Allow upstream to reach this router and LAN (SNAT)'), t('入方向：还需在上级节点把本机内网网段加入本 peer 的 AllowedIPs。开启后放行上级访问本机与内网，并把源地址改写为本机 LAN 地址；本机管理界面与 SSH 也会对上级开放', 'Inbound: also add this LAN subnet to this peer upstream. Also rewrites the source to this LAN address and exposes this router management UI and SSH')),
					switchRow(cLanVia, t('LAN 经隧道出网（自动 SNAT）', 'Route LAN through tunnel (auto SNAT)'), t('经隧道转发的 LAN 流量自动做 SNAT，源地址改写为隧道地址，上级节点无需知道本机网段；是否走隧道由 AllowedIPs 决定，访问对端网段不受本开关影响', 'LAN traffic through the tunnel is SNAT\'ed to the tunnel address; no upstream config needed. Whether traffic enters the tunnel is decided by AllowedIPs; reaching remote subnets is unaffected')),
					lanExtra,
					saveBtn,
				],
			}),
			card({
				class: 'mt-3',
				title: t('危险操作', 'Danger zone'),
				body: delBtn,
			}),
		]);
	}

	const locked = (inst.client_count || 0) > 0;

	const enabled = el('input', { class: 'form-check-input', type: 'checkbox' });
	enabled.checked = !!inst.enabled;
	const port = el('input', { class: 'form-control wgn-mono', value: String(inst.listen_port || '') });
	const addr4 = el('input', { class: 'form-control wgn-mono', value: inst.address4 || '' });
	addr4.disabled = locked;
	const addr6 = el('input', { class: 'form-control wgn-mono', value: inst.address6 || '', placeholder: 'fd00:8::1/64' });
	addr6.disabled = locked;
	const mtu = el('input', { class: 'form-control wgn-mono', value: String(inst.mtu || 1420) });
	const dns = el('input', { class: 'form-control wgn-mono', value: inst.dns || '1.1.1.1' });
	const endpoint = el('input', { class: 'form-control wgn-mono', value: inst.endpoint || '' });
	const nat = el('input', { class: 'form-check-input', type: 'checkbox' });
	nat.checked = !!inst.nat;
	const allow = el('input', { class: 'form-check-input', type: 'checkbox' });
	allow.checked = !!inst.allow_router;
	const isolate = el('input', { class: 'form-check-input', type: 'checkbox' });
	isolate.checked = !!inst.isolate;

	const saveBtn = el('button', { class: 'btn btn-primary' }, [t('保存', 'Save')]);
	saveBtn.addEventListener('click', async () => {
		saveBtn.disabled = true;
		try {
			const body = {
				enabled: enabled.checked,
				listen_port: Number(port.value.trim()) || 0,
				mtu: Number(mtu.value.trim()) || 0,
				dns: dns.value.trim(),
				endpoint: endpoint.value.trim(),
				nat: nat.checked,
				allow_router: allow.checked,
				isolate_clients: isolate.checked,
			description: cDesc.value.trim(),
			};
			if (!locked) {
				body.address4 = addr4.value.trim();
				body.address6 = addr6.value.trim();
			}
			await api.put('/instances/' + name, body);
			toast(t('已保存并应用', 'Saved and applied'), 'success');
			render();
		} catch (e) {
			toast(e.message || String(e), 'danger');
		} finally {
			saveBtn.disabled = false;
		}
	});

	function confirmDelete() {
		const btn = el('button', { class: 'btn btn-danger' }, [t('确认删除', 'Delete')]);
		const m = modal({
			title: t('删除实例', 'Delete instance'),
			body: el('p', {}, [t('将删除实例及其全部设备端、防火墙规则，不可恢复。', 'This removes the instance, all devices and firewall rules.')]),
			footer: [el('button', { class: 'btn btn-link', onclick: () => m.close() }, [t('取消', 'Cancel')]), btn],
		});
		btn.addEventListener('click', async () => {
			btn.disabled = true;
			try {
				await api.del('/instances/' + name);
				m.close();
				toast(t('实例已删除', 'Instance deleted'), 'success');
				go('#/overview');
			} catch (e) {
				toast(e.message || String(e), 'danger');
			} finally {
				btn.disabled = false;
			}
		});
	}

	const basic = card({
		title: inst.role === 'client' ? t('客户端设置', 'Client settings') : t('服务器设置', 'Server settings'),
		body: [
			switchRow(enabled, t('启用实例', 'Enabled')),
			field(t('备注', 'Description'), cDesc, t('仅用于展示，不参与接口名与规则生成', 'Display only; not used in interface names or rules')),
			el('div', { class: 'row' }, [
				el('div', { class: 'col-md-6' }, [field(t('监听端口', 'Listen port'), port)]),
				el('div', { class: 'col-md-6' }, [field('MTU', mtu, t('默认 1420', 'Default 1420'))]),
			]),
			el('div', { class: 'row' }, [
				el('div', { class: 'col-md-6' }, [field(t('隧道 IPv4', 'Tunnel IPv4'), addr4, locked ? t('已有设备端时不可修改', 'Locked while devices exist') : '')]),
				el('div', { class: 'col-md-6' }, [field(t('隧道 IPv6', 'Tunnel IPv6'), addr6, t('可选，例如 fd00:8::1/64', 'Optional, e.g. fd00:8::1/64'))]),
			]),
			el('div', { class: 'row' }, [
				el('div', { class: 'col-md-6' }, [field(t('设备端 DNS', 'Device DNS'), dns, t('作为设备端配置的默认 DNS，设备端单独填写时优先', 'Default DNS for device configs; per-device value wins'))]),
				el('div', { class: 'col-md-6' }, [field(t('公网地址', 'Endpoint'), endpoint, t('写入设备端配置，支持域名；留空取本机网卡地址', 'Written into device configs; empty uses local address'))]),
			]),
			switchRow(nat, t('开启 NAT', 'Enable NAT'), t('对隧道网段做 masquerade，仅作用于出非本接口的流量', 'Masquerade tunnel subnet towards non-tunnel interfaces')),
			switchRow(allow, t('允许访问内网', 'Allow access to LAN'), t('关闭时设备端只能使用隧道地址，无法访问内网服务', 'When off, devices can only reach tunnel addresses')),
			switchRow(isolate, t('设备端互相隔离', 'Isolate devices'), t('阻断同实例设备端之间的转发', 'Drop device-to-device forwarding')),
			saveBtn,
		],
	});

	const danger = card({
		class: 'mt-3',
		title: t('删除实例', 'Delete instance'),
		body: [
			el('p', { class: 'text-secondary' }, [t('删除后接口与全部设备端一并消失。', 'Removes the interface and every device.')]),
			el('button', { class: 'btn btn-outline-danger', onclick: confirmDelete }, [t('删除实例', 'Delete instance')]),
		],
	});

	function exportBackup() {
		api.get('/instances/' + name + '/backup').then((res) => {
			const d = new Date();
			const p2 = (x) => (x < 10 ? '0' : '') + x;
			const fname = 'wg-node-' + name + '-' + d.getFullYear() + p2(d.getMonth() + 1) + p2(d.getDate()) + '.json';
			const a = el('a', {
				href: 'data:application/json;charset=utf-8,' + encodeURIComponent(JSON.stringify(res.backup, null, 2)),
				download: fname,
			});
			document.body.append(a);
			a.click();
			a.remove();
			toast(t('已导出备份', 'Backup exported'), 'success');
		}).catch((e) => toast(e.message || String(e), 'danger'));
	}

	function showRestore() {
		const ta = el('textarea', { class: 'form-control wgn-conf', rows: 10, placeholder: t('粘贴备份 JSON', 'Paste backup JSON') });
		ta.value = '';
		const file = el('input', { type: 'file', accept: '.json,application/json', class: 'form-control mt-2' });
		file.addEventListener('change', () => {
			const f = file.files && file.files[0];
			if (!f) return;
			const reader = new FileReader();
			reader.onload = () => { ta.value = String(reader.result || ''); };
			reader.readAsText(f);
		});
		const btn = el('button', { class: 'btn btn-danger' }, [t('覆盖恢复', 'Restore')]);
		const m = modal({
			title: t('恢复备份', 'Restore backup') + ' · ' + name,
			size: 'modal-lg',
			body: [
				el('p', { class: 'text-secondary' }, [t('将覆盖当前实例的设置与全部设备端。', 'This overwrites current settings and all devices.')]),
				file,
				ta,
			],
			footer: [el('button', { class: 'btn btn-link', onclick: () => m.close() }, [t('取消', 'Cancel')]), btn],
		});
		btn.addEventListener('click', async () => {
			btn.disabled = true;
			try {
				const raw = JSON.parse(ta.value || '{}');
				const backup = raw.backup ? raw.backup : raw;
				await api.post('/instances/' + name + '/backup', { backup });
				m.close();
				toast(t('已恢复', 'Restored'), 'success');
				render();
			} catch (e) {
				toast(e.message || String(e), 'danger');
			} finally {
				btn.disabled = false;
			}
		});
	}

	const backupCard = card({
		class: 'mt-3',
		title: t('备份与恢复', 'Backup & restore'),
		body: [
			el('p', { class: 'text-secondary' }, [t('备份包含服务器私钥与全部设备端私钥，请妥善保管。', 'The backup contains server and device private keys.')]),
			el('div', { class: 'btn-list' }, [
				el('button', { class: 'btn btn-outline-secondary', onclick: exportBackup }, [t('导出备份', 'Export')]),
				el('button', { class: 'btn btn-outline-secondary', onclick: showRestore }, [t('恢复备份', 'Restore')]),
			]),
		],
	});

	return el('div', {}, [
		pageHeader({
			title: t('实例设置', 'Instance settings') + ' · ' + name + (inst.description ? ' · ' + inst.description : ''),
			back: { label: t('返回', 'Back'), onclick: () => go('#/overview') },
		}),
		basic, backupCard, danger,
	]);
}
