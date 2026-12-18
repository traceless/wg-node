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
	const endpoint = el('input', { class: 'form-control wgn-mono', placeholder: t('vpn.example.com 或公网 IP', 'vpn.example.com or public IP') });
	const port = el('input', { class: 'form-control wgn-mono', placeholder: t('留空自动分配', 'auto if empty') });
	const cidr = el('input', { class: 'form-control wgn-mono', placeholder: '10.8.0.1/24' });
	const mtu = el('input', { class: 'form-control wgn-mono', placeholder: '1420' });
	const nat = el('input', { class: 'form-check-input', type: 'checkbox' });
	nat.checked = true;
	const allow = el('input', { class: 'form-check-input', type: 'checkbox' });
	const isolate = el('input', { class: 'form-check-input', type: 'checkbox' });

	const toggle = (input, label) => el('label', { class: 'form-check form-switch' }, [
		input,
		el('span', { class: 'form-check-label' }, [label]),
	]);

	const submit = el('button', { class: 'btn btn-primary' }, [t('创建', 'Create')]);
	const m = modal({
		title: t('新建实例', 'New instance'),
		body: [
			field(t('实例名', 'Name'), name, t('必须以 wgn 开头，例如 wgn0', 'Must start with wgn, e.g. wgn0')),
			field(t('公网地址', 'Endpoint'), endpoint, t('写入客户端配置，可稍后修改', 'Written into client configs')),
			field(t('监听端口', 'Listen port'), port),
			field(t('隧道地址', 'Tunnel address'), cidr),
			field('MTU', mtu),
			toggle(nat, t('开启 NAT（客户端可经本机上网）', 'Enable NAT')),
			toggle(allow, t('允许访问路由器', 'Allow access to router')),
			toggle(isolate, t('客户端互相隔离', 'Isolate clients')),
		],
		footer: [el('button', { class: 'btn btn-link', onclick: () => m.close() }, [t('取消', 'Cancel')]), submit],
	});

	submit.addEventListener('click', async () => {
		submit.disabled = true;
		try {
			const body = {
				name: name.value.trim(),
				endpoint: endpoint.value.trim(),
				nat: nat.checked,
				allow_router: allow.checked,
				isolate_clients: isolate.checked,
			};
			if (port.value.trim()) body.listen_port = Number(port.value.trim());
			if (cidr.value.trim()) body.address4 = cidr.value.trim();
			if (mtu.value.trim()) body.mtu = Number(mtu.value.trim());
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
