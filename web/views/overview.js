import { card, badge, modal, field, toast, el, pageHeader } from '../ui.js';

function statusBadge(inst, t) {
	return inst.enabled
		? badge(t('已启用', 'Enabled'), 'green')
		: badge(t('已停用', 'Disabled'), 'secondary');
}

function roleBadge(inst, t) {
	return badge(inst.role === 'client' ? t('客户端', 'Client') : t('服务端', 'Server'), 'blue');
}

function connBadge(inst, t) {
	if (!inst.enabled)
		return badge(t('已停用', 'Disabled'), 'secondary');
	if (!inst.running)
		return badge(t('未运行', 'Stopped'), 'secondary');
	if (inst.last_handshake_sec === undefined || inst.last_handshake_sec < 0)
		return badge(t('未连接', 'No handshake'), 'yellow');
	if (inst.last_handshake_sec < 180)
		return badge(t('已连接', 'Connected'), 'green');
	return badge(t('握手过期', 'Stale'), 'yellow');
}

function lanBadges(inst, t) {
	const out = [];
	if (inst.allow_upstream)
		out.push(badge(t('上级可访问内网', 'Upstream → LAN'), 'green'));
	if (inst.lan_via_tunnel)
		out.push(badge(t('LAN 经隧道', 'LAN → tunnel'), 'blue'));
	return out.length ? el('div', { class: 'd-flex flex-wrap gap-1' }, out) : '—';
}

function instanceCard(ctx, inst) {
	const { t, go, api, render, toast } = ctx;
	const isClient = inst.role === 'client';
	const toggleBtn = el('button', {
		class: 'btn btn-sm ' + (inst.enabled ? 'btn-outline-danger' : 'btn-outline-success'),
		onclick: async () => {
			toggleBtn.disabled = true;
			try {
				await api.post('/instances/' + inst.name + '/toggle', { enabled: !inst.enabled });
				render();
			} catch (e) {
				toast(e.message || String(e), 'danger');
				toggleBtn.disabled = false;
			}
		},
	}, [inst.enabled ? t('停用', 'Disable') : t('启用', 'Enable')]);
	const body = isClient
		? el('dl', { class: 'wgn-kv mt-2' }, [
			el('dt', {}, [t('隧道地址', 'Address')]),
			el('dd', { class: 'wgn-mono' }, [inst.address4 || '—']),
			el('dt', {}, [t('上级 Endpoint', 'Upstream')]),
			el('dd', { class: 'wgn-mono' }, [(inst.peer && inst.peer.endpoint) || '—']),
			el('dt', {}, [t('内核端点', 'Kernel endpoint')]),
			el('dd', { class: 'wgn-mono' }, [
				inst.kernel_endpoint
					? (inst.peer && inst.peer.endpoint && inst.kernel_endpoint !== inst.peer.endpoint
						? el('span', { class: 'text-warning' }, [inst.kernel_endpoint])
						: inst.kernel_endpoint)
					: '—'
			]),
			el('dt', {}, [t('路由模式', 'Route mode')]),
			el('dd', {}, [inst.peer && inst.peer.route_mode === 'default' ? t('全局接管', 'All traffic') : t('按 AllowedIPs 分流', 'Split by AllowedIPs')]),
			el('dt', {}, [t('内网互访', 'LAN access')]),
			el('dd', {}, [lanBadges(inst, t)]),
			el('dt', {}, [t('公钥', 'Public key')]),
			el('dd', { class: 'wgn-mono' }, [(inst.public_key || '').slice(0, 20) + '…']),
		])
		: el('dl', { class: 'wgn-kv mt-2' }, [
			el('dt', {}, [t('隧道地址', 'Address')]),
			el('dd', { class: 'wgn-mono' }, [inst.address4 || '—']),
			el('dt', {}, [t('监听端口', 'Listen port')]),
			el('dd', { class: 'wgn-mono' }, [String(inst.listen_port || '—')]),
			el('dt', {}, [t('设备端数', 'Devices')]),
			el('dd', {}, [String(inst.client_count || 0)]),
			el('dt', {}, [t('公网地址', 'Endpoint')]),
			el('dd', { class: 'wgn-mono' }, [inst.endpoint || '—']),
			el('dt', {}, [t('公钥', 'Public key')]),
			el('dd', { class: 'wgn-mono' }, [(inst.public_key || '').slice(0, 20) + '…']),
		]);
	return card({
		title: el('div', { class: 'd-flex align-items-center gap-2' }, [
			el('span', { class: 'wgn-brand' }, [inst.name]),
			...(inst.description ? [el('span', { class: 'text-body-secondary small' }, [inst.description])] : []),
			roleBadge(inst, t),
			isClient ? connBadge(inst, t) : statusBadge(inst, t),
		]),
		body,
		footer: isClient
			? [
				el('button', { class: 'btn btn-sm btn-outline-secondary me-2', onclick: () => go('#/settings/' + inst.name) }, [t('设置', 'Settings')]),
				toggleBtn,
			]
			: [
				el('button', { class: 'btn btn-sm btn-outline-secondary me-2', onclick: () => go('#/clients/' + inst.name) }, [t('设备端', 'Devices')]),
				el('button', { class: 'btn btn-sm btn-outline-secondary me-2', onclick: () => go('#/settings/' + inst.name) }, [t('设置', 'Settings')]),
				toggleBtn,
			],
	});
}

function importModal(ctx) {
	const { api, t, render } = ctx;
	const ta = el('textarea', {
		class: 'form-control wgn-mono',
		rows: 12,
		placeholder: '[Interface]\nPrivateKey = ...\nAddress = 10.9.0.2/32\n\n[Peer]\nPublicKey = ...\nEndpoint = vpn.example.com:51820\nAllowedIPs = 0.0.0.0/0',
	});
	const name = el('input', { class: 'form-control wgn-mono', placeholder: t('留空自动命名（wgn0、wgn1…）', 'auto (wgn0, wgn1, ...)') });
	const desc = el('input', { class: 'form-control', placeholder: t('可选，例如：龙门老家', 'Optional, e.g. Longmen home') });
	const up = el('input', { class: 'form-check-input', type: 'checkbox' });
	const via = el('input', { class: 'form-check-input', type: 'checkbox' });
	const submit = el('button', { class: 'btn btn-primary' }, [t('导入', 'Import')]);
	const m = modal({
		title: t('导入客户端配置', 'Import client config'),
		size: 'modal-lg',
		body: [
			field(t('配置内容', 'Config'), ta, t('粘贴服务端生成的 .conf 内容（或任意 WireGuard 客户端配置）', 'Paste a .conf generated by the server or any WireGuard client config')),
			field(t('实例名', 'Name'), name),
			field(t('备注', 'Description'), desc, t('仅用于展示，便于区分实例对应的业务', 'Display only, helps tell instances apart')),
			el('label', { class: 'form-check form-switch' }, [
				up,
				el('span', { class: 'form-check-label' }, [t('允许上级访问本机与内网(SNAT)', 'Allow upstream to reach this router and LAN (SNAT)')]),
			]),
			el('div', { class: 'form-hint' }, [t('开启后放行上级访问本机与内网，并把源地址改写为本机 LAN 地址（内网主机无需隧道网段回程路由）。', 'Allows upstream to reach this router and LAN, rewriting the source to this LAN address so LAN hosts need no route back to the tunnel subnet.')]),
			el('label', { class: 'form-check form-switch mt-2' }, [
				via,
				el('span', { class: 'form-check-label' }, [t('LAN 经隧道出网', 'Route LAN through tunnel')]),
			]),
		],
		footer: [el('button', { class: 'btn btn-link', onclick: () => m.close() }, [t('取消', 'Cancel')]), submit],
	});
	submit.addEventListener('click', async () => {
		submit.disabled = true;
		try {
			const inst = await api.post('/instances/import', {
				config: ta.value,
				name: name.value.trim(),
				description: desc.value.trim(),
				allow_upstream: up.checked,
				lan_via_tunnel: via.checked,
				lan_snat: via.checked,
			});
			toast(t('已导入实例 ', 'Imported ') + inst.name, 'success');
			m.close();
			render();
		} catch (e) {
			toast(e.message || String(e), 'danger');
		} finally {
			submit.disabled = false;
		}
	});
}

function newInstanceModal(ctx) {
	const { api, t, render } = ctx;
	const name = el('input', { class: 'form-control wgn-mono', placeholder: 'wgn0' });
	const role = el('select', { class: 'form-select' }, [
		el('option', { value: 'server' }, [t('服务端（接受客户端连接）', 'Server (accept clients)')]),
		el('option', { value: 'client' }, [t('客户端（连到上级节点）', 'Client (connect upstream)')]),
	]);
	const mtu = el('input', { class: 'form-control wgn-mono', placeholder: '1420' });

	// 服务端字段
	const endpoint = el('input', { class: 'form-control wgn-mono', placeholder: t('留空使用本机网卡地址', 'Empty uses the local interface address') });
	const port = el('input', { class: 'form-control wgn-mono', placeholder: t('留空自动分配', 'auto if empty') });
	const cidr = el('input', { class: 'form-control wgn-mono', placeholder: '10.8.0.1/24' });
	const dns = el('input', { class: 'form-control wgn-mono', value: '1.1.1.1' });
	const nat = el('input', { class: 'form-check-input', type: 'checkbox' });
	nat.checked = true;
	const allow = el('input', { class: 'form-check-input', type: 'checkbox' });
	allow.checked = true;
	const isolate = el('input', { class: 'form-check-input', type: 'checkbox' });

	// 客户端字段
	const cAddr = el('input', { class: 'form-control wgn-mono', placeholder: '10.9.0.2/32' });
	const cPriv = el('input', { class: 'form-control wgn-mono', placeholder: t('留空自动生成', 'auto if empty') });
	const cPub = el('input', { class: 'form-control wgn-mono', placeholder: t('上级节点的公钥', 'Upstream public key') });
	const cPsk = el('input', { class: 'form-control wgn-mono', placeholder: t('可选', 'Optional') });
	const cEp = el('input', { class: 'form-control wgn-mono', placeholder: 'vpn.example.com:51820' });
	const cAllowed = el('input', { class: 'form-control wgn-mono', value: '0.0.0.0/0' });
	const cKa = el('input', { class: 'form-control wgn-mono', value: '25' });
	const cUp = el('input', { class: 'form-check-input', type: 'checkbox' });
	const cVia = el('input', { class: 'form-check-input', type: 'checkbox' });

	const toggle = (input, label) => el('label', { class: 'form-check form-switch' }, [
		input,
		el('span', { class: 'form-check-label' }, [label]),
	]);

	const serverBox = el('div', {}, [
		field(t('公网地址', 'Endpoint'), endpoint, t('写入客户端配置，留空取本机网卡地址', 'Written into client configs; empty uses local address')),
		field(t('监听端口', 'Listen port'), port),
		field(t('隧道地址', 'Tunnel address'), cidr),
		field(t('设备端 DNS', 'Device DNS'), dns, t('写入设备端配置的默认 DNS', 'Default DNS written into device configs')),
		toggle(nat, t('开启 NAT（客户端可经本机上网）', 'Enable NAT')),
		toggle(allow, t('允许访问内网', 'Allow access to LAN')),
		toggle(isolate, t('客户端互相隔离', 'Isolate clients')),
	]);
	const clientBox = el('div', { style: 'display:none' }, [
		field(t('本机隧道地址', 'Tunnel address'), cAddr, t('从上级节点分配，例如 10.9.0.2/32', 'Assigned upstream, e.g. 10.9.0.2/32')),
		field(t('本机私钥', 'Private key'), cPriv, t('留空自动生成', 'Generated if empty')),
		field(t('上级公钥', 'Upstream public key'), cPub),
		field(t('预共享密钥', 'Preshared key'), cPsk, t('可选', 'Optional')),
		field(t('上级 Endpoint', 'Upstream endpoint'), cEp, t('host:port', 'host:port')),
		field(t('AllowedIPs', 'AllowedIPs'), cAllowed, t('0.0.0.0/0 表示全部流量走隧道（自动配置策略路由）', '0.0.0.0/0 routes all traffic through the tunnel')),
		field(t('保活间隔', 'Keepalive'), cKa, t('秒，0 表示关闭', 'seconds, 0 disables')),
		el('label', { class: 'form-check form-switch' }, [
			cUp,
			el('span', { class: 'form-check-label' }, [t('允许上级访问本机与内网(SNAT)', 'Allow upstream to reach this router and LAN (SNAT)')]),
		]),
		el('label', { class: 'form-check form-switch' }, [
			cVia,
			el('span', { class: 'form-check-label' }, [t('LAN 经隧道出网（自动 SNAT）', 'Route LAN through tunnel (auto SNAT)')]),
		]),
		el('div', { class: 'form-hint' }, [t('入方向需在上级节点把本机内网网段加入本 peer 的 AllowedIPs；出方向会自动检测本机 LAN 网段并做 SNAT。是否走隧道由 AllowedIPs 决定，本开关只影响源地址是否改写。', 'Inbound requires adding this LAN subnet upstream; outbound auto-detects LAN subnets and applies SNAT. Whether traffic enters the tunnel is decided by AllowedIPs; this switch only rewrites the source address.')]),
	]);

	role.addEventListener('change', () => {
		const isClient = role.value === 'client';
		serverBox.style.display = isClient ? 'none' : '';
		clientBox.style.display = isClient ? '' : 'none';
	});

	const cDesc = el('input', { class: 'form-control', placeholder: t('可选，例如：龙门老家', 'Optional, e.g. Longmen home') });
	const submit = el('button', { class: 'btn btn-primary' }, [t('创建', 'Create')]);
	const m = modal({
		title: t('新建实例', 'New instance'),
		size: 'modal-lg',
		body: [
			field(t('实例名', 'Name'), name, t('必须以 wgn 开头，例如 wgn0', 'Must start with wgn, e.g. wgn0')),
			field(t('备注', 'Description'), cDesc, t('仅用于展示，便于区分实例对应的业务', 'Display only, helps tell instances apart')),
			field(t('角色', 'Role'), role),
			field('MTU', mtu),
			serverBox,
			clientBox,
		],
		footer: [el('button', { class: 'btn btn-link', onclick: () => m.close() }, [t('取消', 'Cancel')]), submit],
	});

	submit.addEventListener('click', async () => {
		submit.disabled = true;
		try {
			const body = { name: name.value.trim(), role: role.value, description: cDesc.value.trim() };
			if (mtu.value.trim())
				body.mtu = Number(mtu.value.trim());
			if (role.value === 'client') {
				body.address4 = cAddr.value.trim();
				if (cPriv.value.trim())
					body.private_key = cPriv.value.trim();
				body.allow_upstream = cUp.checked;
				body.lan_via_tunnel = cVia.checked;
				body.lan_snat = cVia.checked;
				body.peer = {
					public_key: cPub.value.trim(),
					preshared_key: cPsk.value.trim(),
					endpoint: cEp.value.trim(),
					allowed_ips: cAllowed.value.split(',').map(x => x.trim()).filter(Boolean),
					keepalive: Number(cKa.value.trim() || 0),
				};
			} else {
				body.endpoint = endpoint.value.trim();
				body.dns = dns.value.trim();
				body.nat = nat.checked;
				body.allow_router = allow.checked;
				body.isolate_clients = isolate.checked;
				if (port.value.trim())
					body.listen_port = Number(port.value.trim());
				if (cidr.value.trim())
					body.address4 = cidr.value.trim();
			}
			await api.post('/instances', body);
			toast(t('实例已创建', 'Instance created'), 'success');
			m.close();
			render();
		} catch (e) {
			toast(e.message || String(e), 'danger');
		} finally {
			submit.disabled = false;
		}
	});
}

export default async function overviewView(ctx) {
	const { api, t } = ctx;
	const { instances = [] } = await api.get('/instances');
	const head = pageHeader({
		title: t('实例', 'Instances'),
		actions: [
			el('button', { class: 'btn btn-outline-secondary', onclick: () => importModal(ctx) }, [t('导入配置', 'Import config')]),
			el('button', { class: 'btn btn-primary', onclick: () => newInstanceModal(ctx) }, [t('新建实例', 'New instance')]),
		],
	});
	if (!instances.length) {
		return el('div', {}, [head, card({ body: el('div', { class: 'wgn-empty' }, [t('还没有实例，点击右上角新建。', 'No instances yet.')]) })]);
	}
	return el('div', {}, [head, el('div', { class: 'wgn-grid' }, instances.map(i => instanceCard(ctx, i)))]);
}
