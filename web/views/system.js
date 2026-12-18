import { card, field, toast, el } from '../ui.js';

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

	const oldPass = el('input', { class: 'form-control', type: 'password', autocomplete: 'current-password' });
	const newPass = el('input', { class: 'form-control', type: 'password', autocomplete: 'new-password' });
	const btn = el('button', { class: 'btn btn-primary' }, [t('修改口令', 'Change password')]);
	btn.addEventListener('click', async () => {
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
				el('div', { class: 'col-md-6' }, [field(t('新口令', 'New password'), newPass, t('至少 6 位', 'At least 6 characters'))]),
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

	return el('div', {}, [info, passCard, help]);
}
