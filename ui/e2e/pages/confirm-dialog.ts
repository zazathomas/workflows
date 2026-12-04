import {Locator, Page} from '@playwright/test';

// The app-wide confirmation dialog (`popup.confirm`, a native <dialog> modal),
// which gates both the workflow list's bulk actions and the details page's
// toolbar operations.
export class ConfirmDialog {
    readonly container: Locator;
    readonly ok: Locator;
    readonly cancel: Locator;

    constructor(page: Page) {
        this.container = page.locator('dialog.confirm-dialog');
        this.ok = this.container.getByRole('button', {name: 'OK'});
        this.cancel = this.container.getByRole('button', {name: 'Cancel'});
    }
}
