// 极简双语：t('中文', 'English')，跟随浏览器语言。
const EN = (navigator.language || '').toLowerCase().startsWith('en');

export function t(zh, en) {
	return EN ? en : zh;
}

export function isEN() {
	return EN;
}
