import { card, table, badge, modal, field, toast, el, copyText } from '../ui.js';

function fmtBytes(n) {
	n = Number(n) || 0;
	const units = ['B', 'KB', 'MB', 'GB', 'TB'];
	let i = 0;
	while (n >= 1024 && i < units.length - 1) { n /= 1024; i++; }
	return (i ? n.toFixed(1) : String(n)) + ' ' + units[i];
}

function fmtTs(ts) {
	ts = Number(ts) || 0;
	if (!ts) return '—';
	const d = new Date(ts * 1000);
	const p = (x) => (x < 10 ? '0' : '') + x;
	return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate()) + ' ' + p(d.getHours()) + ':' + p(d.getMinutes());
}

function dateToTs(s) {
	const m = /^(\d{4})-(\d{2})-(\d{2})$/.exec(s || '');
	if (!m) return 0;
	const d = new Date(Number(m[1]), Number(m[2]) - 1, Number(m[3]), 23, 59, 59);
	return Math.floor(d.getTime() / 1000);
}

function tsToDate(ts) {
	ts = Number(ts) || 0;
	if (!ts) return '';
	const d = new Date(ts * 1000);
	const p = (x) => (x < 10 ? '0' : '') + x;
	return d.getFullYear() + '-' + p(d.getMonth() + 1) + '-' + p(d.getDate());
}

function qrNode(text) {
	const box = el('div', { class: 'wgn-qr' });
	try {
		const qr = window.qrcode(0, 'M');
		qr.addData(text);
		qr.make();
		box.innerHTML = qr.createSvgTag({ cellSize: 4, margin: 2 });
	} catch (e) {
		box.append(el('div', { class: 'text-secondary' }, ['二维码生成失败']));
	}
	return box;
}

function showConfig(ctx, client, confText, instName) {
	const { t } = ctx;
	const ta = el('textarea', { class: 'form-control wgn-conf', readonly: true, rows: 14 }, [confText]);
	ta.value = confText;
	const name = (client && client.name) || 'client';

	function download() {
		const a = el('a', {
			href: 'data:text/plain;charset=utf-8,' + encodeURIComponent(confText),
			download: name + '.conf',
		});
		document.body.append(a);
		a.click();
		a.remove();
	}

	const m = modal({
		title: t('设备端配置', 'Device config') + ' · ' + name,
		size: 'modal-lg',
		body: [
			qrNode(confText),
			el('div', { class: 'mt-3' }, [ta]),
		],
		footer: [
			el('button', { class: 'btn btn-link', onclick: () => m.close() }, [t('关闭', 'Close')]),
			el('button', { class: 'btn btn-outline-secondary', onclick: () => copyText(confText) }, [t('复制', 'Copy')]),
			el('button', { class: 'btn btn-primary', onclick: download }, [t('下载 .conf', 'Download .conf')]),
		],
	});
}

function clientForm(ctx, inst, client) {
	const { t } = ctx;
	const name = el('input', { class: 'form-control', value: client ? client.name : '' });
	// 隧道网段按实例的 /24 推导，内网取本机 LAN 的 /24（后端 /system 返回）
	const m = /^(\d+\.\d+\.\d+\.)\d+(\/\d+)?$/.exec((inst && inst.address4) || '');
	const tunNet = m ? m[1] + '0/24' : '';
	const lanList = (ctx.lanCidrs && ctx.lanCidrs.length) ? ctx.lanCidrs.slice() : ['192.168.0.0/24'];
	const presets = [
		['0.0.0.0/0', t('全局（0.0.0.0/0）', 'All traffic (0.0.0.0/0)')],
	];
	if (tunNet)
		presets.push([tunNet, t('仅隧道（' + tunNet + '）', 'Tunnel only (' + tunNet + ')')]);
	presets.push([lanList.concat(tunNet ? [tunNet] : []).join(','), t('内网 + 隧道', 'LAN + tunnel')]);
	presets.push(['__custom__', t('自定义…', 'Custom…')]);
	const preset = el('select', { class: 'form-select' }, presets.map(([v, l]) => el('option', { value: v }, [l])));
	if (client) preset.value = '__custom__';
	const allowed = el('input', { class: 'form-control wgn-mono', value: (client && client.allowed_ips) || '0.0.0.0/0', placeholder: '0.0.0.0/0' });
	const dns = el('input', { class: 'form-control wgn-mono', value: (client && client.dns) || '', placeholder: '1.1.1.1' });
	const mtu = el('input', { class: 'form-control wgn-mono', value: (client && client.mtu) || '', placeholder: t('默认 1420', 'Default 1420') });
	const expires = el('input', { class: 'form-control', type: 'date', value: tsToDate(client && client.expires) });
	const remote = el('input', { class: 'form-control wgn-mono', value: ((client && client.remote_subnets) || []).join(', '), placeholder: '192.168.20.0/24' });

	preset.addEventListener('change', () => {
		if (preset.value !== '__custom__') allowed.value = preset.value;
	});

	return {
		nodes: [
			field(t('名称', 'Name'), name),
			field(t('设备端 AllowedIPs', 'Device AllowedIPs'), preset),
			field('AllowedIPs', allowed),
			el('div', { class: 'row' }, [
				el('div', { class: 'col-md-4' }, [field('DNS', dns)]),
				el('div', { class: 'col-md-4' }, [field('MTU', mtu)]),
				el('div', { class: 'col-md-4' }, [field(t('到期时间', 'Expires'), expires)]),
			]),
			field(t('设备端所在子网', 'Remote subnets'), remote, t('设备端所在内网网段，逗号分隔，如 192.168.20.0/24；用于站点互访', 'LAN subnets behind the device, comma separated')),
		],
		values: () => ({
			name: name.value.trim(),
			allowed_ips: allowed.value.trim(),
			dns: dns.value.trim(),
			mtu: mtu.value.trim(),
			expires: dateToTs(expires.value),
			remote_subnets: remote.value.split(',').map(s => s.trim()).filter(Boolean),
		}),
	};
}

export default async function clientsView(ctx) {
	const { api, t, name, go } = ctx;
	if (!name) return el('div', { class: 'alert alert-warning' }, [t('缺少实例名', 'Missing instance name')]);

	const inst = await api.get('/instances/' + name);
	try {
		const sys = await api.get('/system');
		ctx = Object.assign({}, ctx, { lanCidrs: sys.lan_cidrs || [] });
	} catch (e) {}
	let clients = inst.clients || [];
	let statusMap = {};
	const tableBox = el('div');

	function statusOf(id) {
		return statusMap[id] || null;
	}

	function rowOf(c) {
		const st = statusOf(c.id) || {};
		let stBadge;
		if (c.disabled) stBadge = badge(t('已禁用', 'Disabled'), 'secondary');
		else if (st.online) stBadge = badge(t('在线', 'Online'), 'green');
		else stBadge = badge(t('离线', 'Offline'), 'orange');
		const traffic = (st.rx || st.tx) ? fmtBytes(st.rx) + ' / ' + fmtBytes(st.tx) : '—';
		const ops = el('div', { class: 'btn-list' }, [
			el('button', { class: 'btn btn-sm btn-outline-secondary', onclick: () => showConf(c) }, [t('配置', 'Config')]),
			el('button', { class: 'btn btn-sm btn-outline-secondary', onclick: () => edit(c) }, [t('编辑', 'Edit')]),
			el('button', { class: 'btn btn-sm btn-outline-secondary', onclick: () => toggle(c) }, [c.disabled ? t('启用', 'Enable') : t('禁用', 'Disable')]),
			el('button', { class: 'btn btn-sm btn-outline-danger', onclick: () => remove(c) }, [t('删除', 'Delete')]),
		]);
		return [
			el('div', { class: 'd-flex flex-column' }, [el('span', {}, [c.name]), el('span', { class: 'text-secondary small wgn-mono' }, [(c.public_key || '').slice(0, 12) + '…'])]),
			el('span', { class: 'wgn-mono' }, [c.address4 || '—']),
			stBadge,
			el('span', { class: 'small' }, [fmtTs(st.handshake)]),
			el('span', { class: 'wgn-mono small' }, [traffic]),
			el('span', { class: 'small' }, [c.expires ? fmtTs(c.expires) : '—']),
			ops,
		];
	}

	function renderTable() {
		tableBox.replaceChildren(table(
			[t('名称', 'Name'), t('地址', 'Address'), t('状态', 'Status'), t('最近握手', 'Last handshake'), t('收/发', 'Rx / Tx'), t('到期', 'Expires'), ''],
			clients.map(rowOf),
		));
	}

	async function refreshStatus() {
		try {
			const st = await api.get('/instances/' + name + '/status');
			statusMap = {};
			(st.peers || []).forEach(p => { statusMap[p.id] = p; });
			renderTable();
		} catch (e) { /* 轮询失败静默 */ }
	}

	async function showConf(c) {
		try {
			const res = await api.get('/instances/' + name + '/clients/' + c.id + '/config');
			showConfig(ctx, c, res.config, name);
		} catch (e) {
			toast(e.message || String(e), 'danger');
		}
	}

	function add() {
		const f = clientForm(ctx, inst, null);
		const btn = el('button', { class: 'btn btn-primary' }, [t('创建', 'Create')]);
		const m = modal({
			title: t('添加设备端', 'Add device'),
			body: f.nodes,
			footer: [el('button', { class: 'btn btn-link', onclick: () => m.close() }, [t('取消', 'Cancel')]), btn],
		});
		btn.addEventListener('click', async () => {
			btn.disabled = true;
			try {
				const res = await api.post('/instances/' + name + '/clients', f.values());
				m.close();
				toast(t('设备端已创建', 'Device created'), 'success');
				clients = (await api.get('/instances/' + name)).clients || [];
				renderTable();
				showConfig(ctx, res.client, res.config, name);
			} catch (e) {
				toast(e.message || String(e), 'danger');
			} finally {
				btn.disabled = false;
			}
		});
	}

	function edit(c) {
		const f = clientForm(ctx, inst, c);
		const btn = el('button', { class: 'btn btn-primary' }, [t('保存', 'Save')]);
		const m = modal({
			title: t('编辑设备端', 'Edit device') + ' · ' + c.name,
			body: f.nodes,
			footer: [el('button', { class: 'btn btn-link', onclick: () => m.close() }, [t('取消', 'Cancel')]), btn],
		});
		btn.addEventListener('click', async () => {
			btn.disabled = true;
			try {
				await api.put('/instances/' + name + '/clients/' + c.id, f.values());
				m.close();
				toast(t('已保存', 'Saved'), 'success');
				clients = (await api.get('/instances/' + name)).clients || [];
				renderTable();
			} catch (e) {
				toast(e.message || String(e), 'danger');
			} finally {
				btn.disabled = false;
			}
		});
	}

	async function toggle(c) {
		try {
			await api.post('/instances/' + name + '/clients/' + c.id + '/toggle', { disabled: !c.disabled });
			clients = (await api.get('/instances/' + name)).clients || [];
			renderTable();
			refreshStatus();
		} catch (e) {
			toast(e.message || String(e), 'danger');
		}
	}

	function remove(c) {
		const btn = el('button', { class: 'btn btn-danger' }, [t('确认删除', 'Delete')]);
		const m = modal({
			title: t('删除设备端', 'Delete device'),
			body: el('p', {}, [t('将删除该设备端及其密钥记录。', 'Removes the device and its keys.')]),
			footer: [el('button', { class: 'btn btn-link', onclick: () => m.close() }, [t('取消', 'Cancel')]), btn],
		});
		btn.addEventListener('click', async () => {
			btn.disabled = true;
			try {
				await api.del('/instances/' + name + '/clients/' + c.id);
				m.close();
				toast(t('已删除', 'Deleted'), 'success');
				clients = (await api.get('/instances/' + name)).clients || [];
				renderTable();
			} catch (e) {
				toast(e.message || String(e), 'danger');
			} finally {
				btn.disabled = false;
			}
		});
	}

	renderTable();
	refreshStatus();

	const timer = setInterval(() => {
		if (!document.hidden) refreshStatus();
	}, 5000);
	ctx.setCleanup(() => clearInterval(timer));

	return el('div', {}, [
		el('div', { class: 'd-flex justify-content-between align-items-center mb-3' }, [
			el('div', {}, [
				el('h2', { class: 'm-0' }, [t('设备端', 'Devices') + ' · ' + name]),
				el('div', { class: 'text-secondary small' }, [(inst.address4 || '') + (inst.endpoint ? ' · ' + inst.endpoint : '')]),
			]),
			el('div', {}, [
				el('button', { class: 'btn btn-outline-secondary me-2', onclick: () => go('#/overview') }, [t('返回', 'Back')]),
				el('button', { class: 'btn btn-primary', onclick: add }, [t('添加设备端', 'Add device')]),
			]),
		]),
		card({ body: tableBox }),
	]);
}
