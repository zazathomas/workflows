/* eslint-env browser */
// Put the theme on <html> before first paint, so the token layer resolves the
// right palette and `color-scheme` gives the viewport a matching scrollbar.
// Same order of precedence as `useColorTheme` (src/shared/use-color-theme.ts):
// the stored explicit choice, then the system preference, then dark.
//
// This is a same-origin file rather than an inline <script> so the server's
// Content-Security-Policy can forbid inline scripts.
(function () {
    try {
        var stored = window.localStorage.getItem('argo-ui-theme');
        var dark = stored === 'dark' || stored === 'light' ? stored === 'dark' : !(window.matchMedia && window.matchMedia('(prefers-color-scheme: light)').matches);
        var root = document.documentElement;
        root.classList.add(dark ? 'theme-dark' : 'theme-light');
        if (dark) {
            document.addEventListener('DOMContentLoaded', function () {
                document.body.classList.add('modern-theme-dark');
            });
        }
    } catch (e) {
        // storage can throw in private modes; the app re-derives the theme on mount
    }
})();
