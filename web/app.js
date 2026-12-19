import { api } from './api.js';
import { el } from './ui.js';
import { t } from './i18n.js';
import loginView from './views/login.js';
import overviewView from './views/overview.js';
import settingsView from './views/settings.js';
import clientsView from './views/clients.js';
import systemView from './views/system.js';

const root = document.getElementById('app');

export const state = {
	user: '',
	theme: localStorage.getItem('wgn.theme')
		|| (window.matchMedia && window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light'),
	cleanup: null,
};

function applyTheme() {
	document.documentElement.setAttribute('data-bs-theme', state.theme);
}
applyTheme();

export function go(hash) {
	if (location.hash === hash) render();
	else location.hash = hash;
}

function navLink(label, hash, active) {
	return el('li', { class: 'nav-item' }, [
		el('a', {
			class: 'nav-link' + (active ? ' active' : ''),
			href: hash,
			onclick: (e) => { e.preventDefault(); go(hash); },
		}, [label]),
	]);
}

function header(active) {
	const themeBtn = el('button', {
		class: 'btn btn-ghost-secondary btn-icon',
		title: t('切换主题', 'Toggle theme'),
		onclick: () => {
			state.theme = state.theme === 'dark' ? 'light' : 'dark';
			localStorage.setItem('wgn.theme', state.theme);
			applyTheme();
		},
	}, [state.theme === 'dark' ? '☀' : '☾']);

	const logout = el('a', {
		class: 'nav-link',
		href: '#',
		onclick: async (e) => {
			e.preventDefault();
			try { await api.logout(); } catch (err) { /* 忽略 */ }
			state.user = '';
			render();
		},
	}, [t('退出', 'Sign out')]);

	return el('header', { class: 'navbar navbar-expand-md d-print-none' }, [
		el('div', { class: 'container-xl wgn-container' }, [
			el('div', { class: 'navbar-brand wgn-brand' }, ['wg-node']),
			el('div', { class: 'navbar-nav flex-row order-md-last align-items-center' }, [
				el('div', { class: 'nav-item' }, [themeBtn]),
				el('div', { class: 'nav-item ms-2' }, [logout]),
			]),
			el('div', { class: 'navbar-collapse' }, [
				el('ul', { class: 'navbar-nav wgn-nav' }, [
					navLink(t('实例', 'Instances'), '#/overview', active === 'overview'),
					navLink(t('系统', 'System'), '#/system', active === 'system'),
				]),
			]),
		]),
	]);
}

function parseHash() {
	const raw = (location.hash || '#/overview').replace(/^#\/?/, '');
	const parts = raw.split('/').filter(Boolean);
	return { name: parts[0] || 'overview', arg: parts[1] || '' };
}

async function render() {
	if (state.cleanup) {
		try { state.cleanup(); } catch (e) { /* 忽略 */ }
		state.cleanup = null;
	}
	root.replaceChildren();

	if (!state.user) {
		try {
			const s = await api.session();
			state.user = s.user;
		} catch (e) {
			root.append(loginView({ api, el, t, onLogin: (u) => { state.user = u; render(); } }));
			return;
		}
	}

	const route = parseHash();
	const ctx = {
		api, el, t, state, go, render,
		name: route.arg,
		setCleanup: (fn) => { state.cleanup = fn; },
	};

	const slot = el('div', { class: 'container-xl wgn-container' }, [
		el('div', { class: 'text-secondary py-4 text-center' }, ['…']),
	]);
	root.append(
		header(route.name === 'system' ? 'system' : (route.name === 'overview' ? 'overview' : '')),
		el('div', { class: 'page-wrapper' }, [el('div', { class: 'page-body' }, [slot])]),
	);

	let view;
	try {
		if (route.name === 'settings') view = await settingsView(ctx);
		else if (route.name === 'clients') view = await clientsView(ctx);
		else if (route.name === 'system') view = await systemView(ctx);
		else view = await overviewView(ctx);
	} catch (e) {
		if (e.status === 401) {
			state.user = '';
			return render();
		}
		view = el('div', { class: 'alert alert-danger' }, [String(e.message || e)]);
	}
	slot.replaceChildren(view);
}

window.addEventListener('hashchange', render);

// bootstrap 处理 #token=<访问令牌> 免密登录：fragment 不会进入服务端日志，
// 换取会话后立即从地址栏抹掉，避免被复制或留存在历史记录中。
async function bootstrap() {
	const m = /^#token=([^&]+)/.exec(location.hash || '');
	if (!m) {
		render();
		return;
	}
	const token = decodeURIComponent(m[1]);
	history.replaceState(null, '', location.pathname + location.search);
	try {
		const s = await api.loginToken(token);
		state.user = s.user;
	} catch (e) { /* 令牌无效时退回登录页 */ }
	render();
}

bootstrap();
