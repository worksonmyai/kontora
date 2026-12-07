function themeMediaQuery() {
  return typeof matchMedia === 'function' ? matchMedia('(prefers-color-scheme: dark)') : null;
}
function resolveTheme(preference, query = themeMediaQuery()) {
  if (preference === 'light' || preference === 'dark') return preference;
  return (query?.matches ?? true) ? 'dark' : 'light';
}
function applyTheme(palette) {
  document.documentElement.dataset.theme = palette;
  document.documentElement.style.colorScheme = palette;
}
// Read from the current URL only, so an unhinted page in the same tab is standalone again.
if (typeof location !== 'undefined' && new URLSearchParams(location.search).get('ui') === 'bb') {
  document.documentElement.dataset.ui = 'bb';
}
// The bb layout follows the device theme, not the saved one.
applyTheme(resolveTheme(document.documentElement.dataset.ui === 'bb' ? 'system' : document.documentElement.dataset.themePreference));
