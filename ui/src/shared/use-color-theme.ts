import {useEffect, useState} from 'react';

export type Theme = 'light' | 'dark';

/** Same key as the pre-paint boot script in `assets/js/theme-boot.js`. */
export const THEME_STORAGE_KEY = 'argo-ui-theme';
const LIGHT_SCHEME_QUERY = '(prefers-color-scheme: light)';

function readStoredTheme(): Theme | null {
    try {
        const storedTheme = window.localStorage.getItem(THEME_STORAGE_KEY);
        return storedTheme === 'light' || storedTheme === 'dark' ? storedTheme : null;
    } catch {
        return null;
    }
}

function writeStoredTheme(theme: Theme | null) {
    try {
        if (theme) {
            window.localStorage.setItem(THEME_STORAGE_KEY, theme);
        } else {
            window.localStorage.removeItem(THEME_STORAGE_KEY);
        }
    } catch {
        // Storage can be unavailable (private modes); the choice then lasts for this page only.
    }
}

// The operating system preference, dark when the browser cannot tell.
function getSystemTheme(): Theme {
    return window.matchMedia?.(LIGHT_SCHEME_QUERY).matches ? 'light' : 'dark';
}

/**
 * The colour theme: the user's explicit choice when there is one, otherwise the
 * operating system preference, which is followed when it changes. Only an
 * explicit choice is stored, and choosing the system theme clears it again.
 */
export function useColorTheme(): {theme: Theme; toggleTheme: () => void} {
    const [storedTheme, setStoredTheme] = useState<Theme | null>(readStoredTheme);
    const [systemTheme, setSystemTheme] = useState<Theme>(getSystemTheme);

    useEffect(() => {
        const query = window.matchMedia?.(LIGHT_SCHEME_QUERY);
        if (!query) {
            return;
        }
        const update = () => setSystemTheme(query.matches ? 'light' : 'dark');
        query.addEventListener?.('change', update);
        return () => query.removeEventListener?.('change', update);
    }, []);

    const theme = storedTheme ?? systemTheme;

    function toggleTheme() {
        const next: Theme = theme === 'dark' ? 'light' : 'dark';
        const choice = next === systemTheme ? null : next;
        writeStoredTheme(choice);
        setStoredTheme(choice);
    }

    return {theme, toggleTheme};
}
