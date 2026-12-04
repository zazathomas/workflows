import {expect, Locator, Page} from '@playwright/test';

import {NAMESPACE} from '../fixtures/auth';

// Page object for the workflows list (ui/src/workflows/components/workflows-list).
export class WorkflowListPage {
    readonly nameFilter: Locator;
    readonly submitButton: Locator;

    constructor(private readonly page: Page) {
        // The name filter is an unlabelled InputFilter; workflow-filters.tsx tags
        // its container with data-testid="workflow-name-filter".
        this.nameFilter = page.getByTestId('workflow-name-filter').locator('input');
        this.submitButton = page.getByRole('button', {name: 'Run job'});
    }

    async goto(): Promise<void> {
        await this.page.goto('workflows');
    }

    /**
     * The row's name link in the runs table, matched by its stable details-page
     * href. A run also has a link in its mobile card and in its details drawer,
     * so the table's row header is what identifies the row. The href carries a
     * `?uid=` query, so `name?` cannot match a longer name with the same prefix.
     */
    row(name: string): Locator {
        return this.page.locator(`a[role="rowheader"][href*="/workflows/${NAMESPACE}/${name}?"]`);
    }

    /** The phase icon within a given row's status cell. */
    rowStatusIcon(name: string): Locator {
        // Scope to the row container holding this workflow's name link, then its
        // status cell (a stable data-testid), rather than walking the row markup.
        return this.page
            .locator('.workflows-list__row-container')
            .filter({has: this.row(name)})
            .getByTestId('workflow-status')
            .locator('i');
    }

    async filterByName(name: string): Promise<void> {
        // InputFilter only commits the filter (a list refetch) on Enter, and its
        // Enter handler reads React state rather than the input's live value. Wait
        // until the controlled input reflects `name` — i.e. React has flushed the
        // fill() update into state — before pressing Enter, else a stale/empty
        // value can be committed and the list won't filter.
        await this.nameFilter.fill(name);
        await expect(this.nameFilter).toHaveValue(name);
        await this.nameFilter.press('Enter');
    }

    async openWorkflow(name: string): Promise<void> {
        await this.row(name).click();
        await expect(this.page).toHaveURL(new RegExp(`/workflows/${NAMESPACE}/${name}`));
    }

    /**
     * Creates a workflow through the run job panel, taking the pre-filled example
     * manifest (ui/src/shared/examples.ts) exactly as offered: the editor is
     * Monaco, so tests must not type into it.
     */
    async submitExampleWorkflow(): Promise<void> {
        await this.submitButton.click();
        const panel = this.page.getByRole('dialog', {name: 'run job panel'});
        // The panel opens on a job picker; this button switches it to the full
        // editor, which seeds itself with the example manifest.
        await panel.getByRole('button', {name: /Use the full workflow editor/}).click();
        await panel.getByRole('button', {name: 'Create'}).click();
    }

    /**
     * The selection checkbox in a given workflow's table row, which arms the bulk
     * toolbar. The mobile card repeats it, so this is scoped to the desktop row.
     */
    rowCheckbox(name: string): Locator {
        return this.page
            .locator('.workflows-list__row-container')
            .filter({has: this.row(name)})
            .locator('.workflows-row__desktop input[type=checkbox]');
    }

    /** A bulk action button, enabled only while at least one row is selected. */
    bulkAction(title: string): Locator {
        return this.page.locator('.workflows-toolbar__actions').getByRole('button', {name: title});
    }
}
