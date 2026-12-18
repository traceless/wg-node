export default function loginView({ api, el, t, onLogin }) {
	const user = el('input', { class: 'form-control', value: 'admin', autocomplete: 'username' });
	const pass = el('input', { class: 'form-control', type: 'password', autocomplete: 'current-password', placeholder: '••••••' });
	const errBox = el('div', { class: 'alert alert-danger d-none' });
	const btn = el('button', { class: 'btn btn-primary w-100', type: 'submit' }, [t('登录', 'Sign in')]);

	const form = el('form', {
		onsubmit: async (e) => {
			e.preventDefault();
			errBox.classList.add('d-none');
			btn.disabled = true;
			try {
				const res = await api.login(user.value.trim(), pass.value);
				onLogin(res.user);
			} catch (err) {
				errBox.textContent = err.message || String(err);
				errBox.classList.remove('d-none');
			} finally {
				btn.disabled = false;
			}
		},
	}, [
		el('div', { class: 'mb-3' }, [
			el('label', { class: 'form-label' }, [t('用户名', 'Username')]),
			user,
		]),
		el('div', { class: 'mb-3' }, [
			el('label', { class: 'form-label' }, [t('口令', 'Password')]),
			pass,
		]),
		errBox,
		btn,
	]);

	return el('div', { class: 'wgn-login' }, [
		el('div', { class: 'card' }, [
			el('div', { class: 'card-body' }, [
				el('h1', { class: 'h3 mb-1 wgn-brand' }, ['wg-node']),
				el('div', { class: 'text-secondary mb-4' }, [t('WireGuard 管理面板', 'WireGuard control panel')]),
				form,
			]),
		]),
	]);
}
