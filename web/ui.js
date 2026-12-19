export function el(tag, attrs = {}, children = []) {
	const n = document.createElement(tag);
	for (const [k, v] of Object.entries(attrs || {})) {
		if (v === null || v === undefined || v === false) continue;
		if (k === 'class') n.className = v;
		else if (k === 'text') n.textContent = v;
		else if (k.startsWith('on') && typeof v === 'function') n.addEventListener(k.slice(2).toLowerCase(), v);
		else if (k === 'value' || k === 'checked' || k === 'disabled' || k === 'selected') n[k] = v;
		else n.setAttribute(k, v === true ? '' : v);
	}
	for (const c of [].concat(children)) {
		if (c === null || c === undefined || c === false) continue;
		n.append(c.nodeType ? c : document.createTextNode(String(c)));
	}
	return n;
}

export function card({ title, subtitle, actions, body, footer, class: cls }) {
	const head = (title || actions)
		? el('div', { class: 'card-header' }, [
			el('div', {}, [
				title ? el('h3', { class: 'card-title' }, [title]) : null,
				subtitle ? el('div', { class: 'text-secondary small' }, [subtitle]) : null,
			]),
			actions ? el('div', { class: 'card-actions' }, [].concat(actions)) : null,
		])
		: null;
	return el('div', { class: 'card ' + (cls || '') }, [
		head,
		body ? el('div', { class: 'card-body' }, [].concat(body)) : null,
		footer ? el('div', { class: 'card-footer' }, [].concat(footer)) : null,
	]);
}

// pageHeader 统一页面头部：左侧返回 + 标题，右侧操作按钮。
export function pageHeader({ title, subtitle, actions, back }) {
	return el('div', { class: 'd-flex flex-wrap justify-content-between align-items-center gap-2 mb-3' }, [
		el('div', { class: 'd-flex align-items-center gap-2' }, [
			back ? el('button', {
				class: 'btn btn-sm btn-outline-secondary wgn-back',
				title: back.label,
				'aria-label': back.label,
				onclick: back.onclick,
			}, ['←']) : null,
			el('div', {}, [
				el('h2', { class: 'm-0' }, [title]),
				subtitle ? el('div', { class: 'text-secondary small mt-1' }, [subtitle]) : null,
			]),
		]),
		actions ? el('div', { class: 'btn-list' }, [].concat(actions)) : null,
	]);
}

export function table(headers, rows) {
	return el('div', { class: 'table-responsive' }, [
		el('table', { class: 'table table-vcenter card-table table-sm' }, [
			el('thead', {}, [el('tr', {}, headers.map(h => el('th', {}, [h])))]),
			el('tbody', {}, rows.length ? rows.map(r => el('tr', {}, r.map(c => el('td', {}, [c])))) : [
				el('tr', {}, [el('td', { colspan: String(headers.length), class: 'text-secondary' }, ['—'])]),
			]),
		]),
	]);
}

export function badge(text, color) {
	return el('span', { class: 'badge bg-' + (color || 'secondary') + '-lt' }, [text]);
}

export function field(label, control, help) {
	return el('div', { class: 'mb-3' }, [
		el('label', { class: 'form-label' }, [label]),
		control,
		help ? el('div', { class: 'form-hint' }, [help]) : null,
	]);
}

export function modal({ title, body, footer, size }) {
	const backdrop = el('div', { class: 'modal-backdrop fade show' });
	const wrap = el('div', { class: 'modal d-block', tabindex: '-1', style: 'background:rgba(0,0,0,.35)' }, [
		el('div', { class: 'modal-dialog modal-dialog-centered ' + (size || '') }, [
			el('div', { class: 'modal-content' }, [
				el('div', { class: 'modal-header' }, [
					el('h5', { class: 'modal-title' }, [title]),
					el('button', { class: 'btn-close', 'aria-label': 'close', onclick: () => close() }),
				]),
				el('div', { class: 'modal-body' }, [].concat(body)),
				footer ? el('div', { class: 'modal-footer' }, [].concat(footer)) : null,
			]),
		]),
	]);
	document.body.append(backdrop, wrap);
	function close() { wrap.remove(); backdrop.remove(); }
	return { close, wrap };
}

export function toast(message, type) {
	const box = document.getElementById('toasts');
	if (!box) return;
	const node = el('div', { class: 'alert alert-' + (type || 'info') + ' alert-dismissible shadow', role: 'alert' }, [
		el('div', {}, [message]),
		el('button', { class: 'btn-close', onclick: () => node.remove() }),
	]);
	box.append(node);
	setTimeout(() => node.remove(), 4000);
}

export async function copyText(text) {
	try {
		if (navigator.clipboard && window.isSecureContext) {
			await navigator.clipboard.writeText(text);
		} else {
			// HTTP 下 navigator.clipboard 不可用，退回 textarea 方案
			const ta = document.createElement('textarea');
			ta.value = text;
			ta.style.position = 'fixed';
			ta.style.opacity = '0';
			document.body.appendChild(ta);
			ta.select();
			const ok = document.execCommand('copy');
			document.body.removeChild(ta);
			if (!ok) throw new Error('copy failed');
		}
		toast('已复制', 'success');
	} catch (e) {
		toast('复制失败，请手动选择文本', 'warning');
	}
}

export function loading(text) {
	return el('div', { class: 'text-secondary py-4 text-center' }, [text || '…']);
}
