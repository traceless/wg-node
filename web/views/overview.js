import { card, badge, modal, field, toast, el } from '../ui.js';

function statusBadge(inst, t) {
	return inst.enabled
		? badge(t('已启用', 'Enabled'), 'green')
		: badge(t('已停用', 'Disabled'), 'secondary');
}

function instanceCard(ctx, inst) {
	const { t, go } = ctx;
	return card({
		title: el('div', { class: 'd-flex align-items-center gap-2' }, [
			el('span', { class: 'wgn-brand' }, [inst.name]),
			badge(inst.role, 'blue'),
			statusBadge(inst, t),
		]),
		body: el('dl', { class: 'wgn-kv mt-2' }, [
			el('dt', {}, [t('隧道地址', 'Address')]),
			el('dd', { class: 'wgn-mono' }, [inst.address4 || '—']),
			el('dt', {}, [t('监听端口', 'Listen port')]),
			el('dd', { class: 'wgn-mono' }, [String(inst.listen_port || '—')]),
			el('dt', {}, [t('客户端', 'Clients')]),
			el('dd', {}, [String(inst.client_count || 0)]),
			el('dt', {}, [t('公网地址', 'Endpoint')]),
			el('dd', { class: 'wgn-mono' }, [inst.endpoint || '—']),
			el('dt', {}, [t('公钥', 'Public key')]),
			el('dd', { class: 'wgn-mono' }, [(inst.public_key || '').slice(0, 20) + '…']),
		]),
		footer: [
			el('button', { class: 'btn btn-sm btn-outline-secondary me-2', onclick: () => go('#/clients/' + inst.name) }, [t('客户端', 'Clients')]),
			el('button', { class: 'btn btn-sm btn-outline-secondary', onclick: () => go('#/settings/' + inst.name) }, [t('设置', 'Settings')]),
		],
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
	const endpoint = el('input', { class: 'form-control wgn-mono', placeholder: t('vpn.example.com 或公网 IP', 'vpn.example.com or public IP') });
	const port = el('input', { class: 'form-control wgn-mono', placeholder: t('留空自动分配', 'auto if empty') });
	const cidr = el('input', { class: 'form-control wgn-mono', placeholder: '10.8.0.1/24' });
	const nat = el('input', { class: 'form-check-input', type: 'checkbox' });
	nat.checked = true;
	const allow = el('input', { class: 'form-check-input', type: 'checkbox' });
	const isolate = el('input', { class: 'form-check-input', type: 'checkbox' });

	// 客户端字段
	const cAddr = el('input', { class: 'form-control wgn-mono', placeholder: '10.9.0.2/32' });
	const cPriv = el('input', { class: 'form-control wgn-mono', placeholder: t('留空自动生成', 'auto if empty') });
	const cPub = el('input', { class: 'form-control wgn-mono', placeholder: t('上级节点的公钥', 'Upstream public key') });
	const cPsk = el('input', { class: 'form-control wgn-mono', placeholder: t('可选', 'Optional') });
	const cEp = el('input', { class: 'form-control wgn-mono', placeholder: 'vpn.example.com:51820' });
	const cAllowed = el('input', { class: 'form-control wgn-mono', value: '0.0.0.0/0' });
	const cKa = el('input', { class: 'form-control wgn-mono', value: '25' });
	const cLan = el('input', { class: 'form-check-input', type: 'checkbox' });

	const toggle = (input, label) => el('label', { class: 'form-check form-switch' }, [
		input,
		el('span', { class: 'form-check-label' }, [label]),
	]);

	const serverBox = el('div', {}, [
		field(t('公网地址', 'Endpoint'), endpoint, t('写入客户端配置，可稍后修改', 'Written into client configs')),
		field(t('监听端口', 'Listen port'), port),
		field(t('隧道地址', 'Tunnel address'), cidr),
		toggle(nat, t('开启 NAT（客户端可经本机上网）', 'Enable NAT')),
		toggle(allow, t('允许访问路由器', 'Allow access to router')),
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
			cLan,
			el('span', { class: 'form-check-label' }, [t('允许上级访问本机内网', 'Allow upstream to reach this LAN')]),
		]),
		el('div', { class: 'form-hint' }, [t('开启后还需在上级节点把本机内网网段（如 192.168.5.0/24）加入本客户端 peer 的 AllowedIPs，并在本机填写包含该网段的 AllowedIPs。', 'Also add this LAN subnet to this peer on the upstream server, and include it in AllowedIPs here.')]),
	]);

	role.addEventListener('change', () => {
		const isClient = role.value === 'client';
		serverBox.style.display = isClient ? 'none' : '';
		clientBox.style.display = isClient ? '' : 'none';
	});

	const submit = el('button', { class: 'btn btn-primary' }, [t('创建', 'Create')]);
	const m = modal({
		title: t('新建实例', 'New instance'),
		size: 'modal-lg',
		body: [
			field(t('实例名', 'Name'), name, t('必须以 wgn 开头，例如 wgn0', 'Must start with wgn, e.g. wgn0')),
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
			const body = { name: name.value.trim(), role: role.value };
			if (mtu.value.trim())
				body.mtu = Number(mtu.value.trim());
			if (role.value === 'client') {
				body.address4 = cAddr.value.trim();
				if (cPriv.value.trim())
					body.private_key = cPriv.value.trim();
				body.allow_lan = cLan.checked;
				body.peer = {
					public_key: cPub.value.trim(),
					preshared_key: cPsk.value.trim(),
					endpoint: cEp.value.trim(),
					allowed_ips: cAllowed.value.split(',').map(x => x.trim()).filter(Boolean),
					keepalive: Number(cKa.value.trim() || 0),
				};
			} else {
				body.endpoint = endpoint.value.trim();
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
	const head = el('div', { class: 'd-flex justify-content-between align-items-center mb-3' }, [
		el('h2', { class: 'm-0' }, [t('实例', 'Instances')]),
		el('button', { class: 'btn btn-primary', onclick: () => newInstanceModal(ctx) }, [t('新建实例', 'New instance')]),
	]);
	if (!instances.length) {
		return el('div', {}, [head, card({ body: el('div', { class: 'wgn-empty' }, [t('还没有实例，点击右上角新建。', 'No instances yet.')]) })]);
	}
	return el('div', {}, [head, el('div', { class: 'wgn-grid' }, instances.map(i => instanceCard(ctx, i)))]);
}
