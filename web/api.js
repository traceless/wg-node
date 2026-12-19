async function req(method, path, body) {
	const opt = { method, credentials: 'same-origin', headers: {} };
	if (body !== undefined) {
		opt.headers['Content-Type'] = 'application/json';
		opt.body = JSON.stringify(body);
	}
	const res = await fetch('/api/v1' + path, opt);
	let data = null;
	try { data = await res.json(); } catch (e) { /* 非 JSON 响应 */ }
	if (!res.ok) {
		const msg = (data && data.error && data.error.message) || ('HTTP ' + res.status);
		const err = new Error(msg);
		err.status = res.status;
		throw err;
	}
	return data;
}

export const api = {
	get: p => req('GET', p),
	post: (p, b) => req('POST', p, b),
	put: (p, b) => req('PUT', p, b),
	del: p => req('DELETE', p),
	login: (user, password) => req('POST', '/login', { user, password }),
	loginToken: token => req('POST', '/login/token', { token }),
	logout: () => req('POST', '/logout'),
	session: () => req('GET', '/session'),
};
