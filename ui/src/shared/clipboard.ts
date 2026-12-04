/**
 * Copy text to the clipboard.
 *
 * `navigator.clipboard` needs a secure context, and an argo-server served over
 * plain http on a LAN address is not one, so the legacy selection path stays as
 * a fallback. Returns a boolean instead of throwing: callers decide what to say
 * when the copy fails.
 */
export async function copyText(text: string): Promise<boolean> {
    try {
        if (navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
            await navigator.clipboard.writeText(text);
            return true;
        }
    } catch {
        // Fall through to the legacy path: permission denial and non-secure
        // contexts both land here.
    }
    return legacyCopy(text);
}

function legacyCopy(text: string): boolean {
    // Selecting the temporary field moves focus; put it back afterwards so a
    // keyboard user stays on the control they activated.
    const previousFocus = document.activeElement as HTMLElement | null;
    const textarea = document.createElement('textarea');
    textarea.value = text;
    textarea.setAttribute('readonly', '');
    textarea.style.position = 'fixed';
    textarea.style.top = '0';
    textarea.style.left = '0';
    textarea.style.opacity = '0';
    document.body.appendChild(textarea);
    try {
        textarea.select();
        return document.execCommand('copy');
    } catch {
        return false;
    } finally {
        document.body.removeChild(textarea);
        previousFocus?.focus({preventScroll: true});
    }
}
