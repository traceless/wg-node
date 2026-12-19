import { card, table, badge, field, toast, el, pageHeader } from '../ui.js';

export default async function systemView(ctx) {
	const { api, t } = ctx;
	const sys = await api.get('/system');
	const fw = sys.firewall || {};

	const info = card({
		title: t('运行信息', 'Runtime'),
		body: el('dl', { class: 'wgn-kv' }, [
			el('dt', {}, [t('版本', 'Version')]),
			el('dd', { class: 'wgn-mono' }, [sys.version || '—']),
			el('dt', {}, [t('内核', 'Kernel')]),
			el('dd', { class: 'wgn-mono' }, [sys.kernel || '—']),
			el('dt', {}, [t('系统', 'OS')]),
			el('dd', { class: 'wgn-mono' }, [sys.os || '—']),
			el('dt', {}, [t('防火墙', 'Firewall')]),
			el('dd', {}, [
				fw.available
					? (fw.error ? t('nft 可用，但应用失败：', 'nft available, apply failed: ') + fw.error : t('nft 可用', 'nft available'))
					: t('未检测到 nft，规则不会应用', 'nft not found, rules are not applied'),
			]),
		]),
	});

	// ---- 自检与修复 ----
	const issuesBox = el('div', { class: 'mt-3' }, [
		el('div', { class: 'text-secondary' }, [t('尚未运行自检', 'Not checked yet')]),
	]);

	function renderIssues(list) {
		if (!list.length) {
			issuesBox.replaceChildren(el('div', { class: 'alert alert-success mb-0' }, [
				t('未发现问题', 'No issues found'),
			]));
			return;
		}
		issuesBox.replaceChildren(table(
			[t('级别', 'Level'), t('范围', 'Scope'), t('说明', 'Detail'), t('可修复', 'Fixable')],
			list.map(it => [
				badge(it.level === 'error' ? t('错误', 'error') : t('提示', 'warning'), it.level === 'error' ? 'red' : 'orange'),
				el('span', { class: 'wgn-mono' }, [it.scope || 'system']),
				el('span', { class: 'small' }, [it.detail || it.code]),
				it.fixable ? badge(t('是', 'yes'), 'green') : el('span', { class: 'text-secondary small' }, ['—']),
			]),
		));
	}

	const checkBtn = el('button', { class: 'btn btn-outline-secondary me-2' }, [t('运行自检', 'Run check')]);
	const repairBtn = el('button', { class: 'btn btn-primary' }, [t('一键修复', 'Repair')]);

	checkBtn.addEventListener('click', async () => {
		checkBtn.disabled = true;
		try {
			const res = await api.get('/system/check');
			renderIssues(res.issues || []);
		} catch (e) {
			toast(e.message || String(e), 'danger');
		} finally {
			checkBtn.disabled = false;
		}
	});

	repairBtn.addEventListener('click', async () => {
		repairBtn.disabled = true;
		try {
			const res = await api.post('/system/repair', {});
			renderIssues(res.issues || []);
			const n = (res.fixed || []).length;
			toast(n ? t('已尝试修复，仍有 ' + n + ' 项失败', 'Repair attempted, ' + n + ' failures') : t('修复完成', 'Repair done'), n ? 'warning' : 'success');
		} catch (e) {
			toast(e.message || String(e), 'danger');
		} finally {
			repairBtn.disabled = false;
		}
	});

	const checkCard = card({
		class: 'mt-3',
		title: t('配置自检', 'Configuration check'),
		subtitle: t('对比配置与内核实际状态', 'Compare config with kernel state'),
		actions: [checkBtn, repairBtn],
		body: [issuesBox],
	});

	const oldPass = el('input', { class: 'form-control', type: 'password', autocomplete: 'current-password', maxlength: '128' });
	const newPass = el('input', { class: 'form-control', type: 'password', autocomplete: 'new-password', maxlength: '128' });
	const btn = el('button', { class: 'btn btn-primary' }, [t('修改口令', 'Change password')]);
	btn.addEventListener('click', async () => {
		if (newPass.value.length < 8 || newPass.value.length > 128) {
			toast(t('新口令长度需为 8-128 位', 'New password must be 8-128 characters'), 'danger');
			return;
		}
		btn.disabled = true;
		try {
			await api.post('/password', { old: oldPass.value, new: newPass.value });
			oldPass.value = '';
			newPass.value = '';
			toast(t('口令已更新', 'Password updated'), 'success');
		} catch (e) {
			toast(e.message || String(e), 'danger');
		} finally {
			btn.disabled = false;
		}
	});

	const passCard = card({
		class: 'mt-3',
		title: t('修改口令', 'Change password'),
		body: [
			el('div', { class: 'row' }, [
				el('div', { class: 'col-md-6' }, [field(t('原口令', 'Current password'), oldPass)]),
				el('div', { class: 'col-md-6' }, [field(t('新口令', 'New password'), newPass, t('8-128 位', '8-128 characters'))]),
			]),
			btn,
		],
	});

	const help = card({
		class: 'mt-3',
		title: t('说明', 'Notes'),
		body: el('ul', { class: 'mb-0 text-secondary' }, [
			el('li', {}, [t('本工具直接管理内核 WireGuard 接口（wgn*），不会出现在 LuCI/网络管理器中。', 'Interfaces (wgn*) are managed directly and do not appear in LuCI.')]),
			el('li', {}, [t('防火墙写在独立的 inet wg_node 表，不修改系统既有规则。', 'Firewall rules live in the dedicated inet wg_node table.')]),
			el('li', {}, [t('备份文件包含私钥，请妥善保管。', 'Backups contain private keys, keep them safe.')]),
		]),
	});

	return el('div', {}, [
		pageHeader({ title: t('系统', 'System') }),
		info, checkCard, passCard, help,
	]);
}
