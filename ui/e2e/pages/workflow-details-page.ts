import {expect, Locator, Page} from '@playwright/test';

import {NAMESPACE} from '../fixtures/auth';

/** Escapes `value` for embedding in a RegExp; workflow names contain `.` and `-`. */
function quote(value: string): string {
    return value.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
}

// Page object for the workflow details page (ui/src/workflows/components/workflow-details):
// its command bar, view tabs, the DAG graph and the node-info side panel.
export class WorkflowDetailsPage {
    readonly actions: Locator;
    readonly graph: Locator;
    readonly nodeInfo: Locator;
    readonly panel: Locator;

    constructor(private readonly page: Page) {
        // The command bar shows the primary operations (Retry, Resubmit, Resume)
        // and Logs as buttons; every other operation sits in the More actions menu.
        this.actions = page.locator('.workflow-details__actions');
        this.graph = page.locator('.graph');
        this.nodeInfo = page.locator('.workflow-node-info');
        this.panel = page.locator('.sliding-panel--opened .sliding-panel__body');
    }

    async goto(name: string): Promise<void> {
        await this.page.goto(`workflows/${NAMESPACE}/${name}`);
    }

    /** The name of the workflow currently shown — the only place a UI-created name surfaces. */
    async currentWorkflowName(): Promise<string> {
        const pattern = new RegExp(`/workflows/${NAMESPACE}/([^/?#]+)`);
        await expect(this.page).toHaveURL(pattern);
        const match = pattern.exec(this.page.url());
        if (!match) {
            throw new Error(`not on a workflow details page: ${this.page.url()}`);
        }
        return match[1];
    }

    /**
     * Waits for an operation that creates a *new* workflow (resubmit, submit) to
     * redirect away from `name`, then returns the new workflow's name.
     */
    async waitForRedirectFrom(name: string): Promise<string> {
        await expect(this.page).not.toHaveURL(new RegExp(`/workflows/${NAMESPACE}/${quote(name)}(?:[?#]|$)`));
        return this.currentWorkflowName();
    }

    /**
     * A command-bar button: a primary operation (Retry, Resubmit, Resume) or
     * Logs. WorkflowOperationsMap only offers the operations that are legal for
     * the current phase, so these appear and disappear as a workflow progresses.
     */
    operation(title: string): Locator {
        return this.actions.getByRole('button', {name: title, exact: true});
    }

    /**
     * Runs an operation wherever the command bar puts it: as a button, or as an
     * item in the More actions menu (Stop, Terminate, Delete, ...). Waiting for
     * the item is itself an assertion that the page reflects the live phase.
     */
    async runOperation(title: string): Promise<void> {
        const button = this.operation(title);
        const more = this.actions.getByRole('button', {name: /More actions/});
        // Both render together once the workflow has loaded; wait for that before
        // deciding where the operation lives.
        await expect(button.or(more).first()).toBeVisible();
        if (await button.isVisible()) {
            await button.click();
            return;
        }
        await this.actions.getByRole('button', {name: /More actions/}).click();
        await this.page.getByRole('menuitem', {name: title, exact: true}).click();
    }

    async openTab(title: 'Overview' | 'Graph' | 'Events' | 'Timeline'): Promise<void> {
        await this.page.getByRole('tablist', {name: 'Workflow views'}).getByRole('tab', {name: title}).click();
    }

    /** The value cell of a row in the Overview tab's attribute table, e.g. `Status`. */
    summaryAttribute(title: string): Locator {
        return this.page
            .locator('.white-box__details-row')
            .filter({has: this.page.getByText(title, {exact: true})})
            .locator('.columns.small-9');
    }

    /**
     * A node in the DAG. Each node is an SVG group holding a `<title>` of
     * `"<nodeId> (<label>)"` alongside the clickable inner `g.node`. Anchoring on
     * the bracketed label keeps this independent of the generated node id and of
     * the line-wrapping graph-panel applies to the visible label.
     */
    node(label: string): Locator {
        return this.graph
            .locator('svg > g > g')
            .filter({has: this.page.locator('title', {hasText: new RegExp(`\\(${quote(label)}\\)$`)})})
            .locator('g.node');
    }

    async openNode(label: string): Promise<void> {
        await this.node(label).click();
        await expect(this.nodeInfo).toBeVisible();
    }

    /**
     * The value cell for `title` in the node-info summary grid. AttributeRows
     * renders each pair as two sibling `<div>`s with nothing to tell them apart,
     * so the value is addressed as the label's next sibling. Only the selected
     * tab's content is mounted, so titles shared with other tabs stay unambiguous.
     */
    nodeAttribute(title: string): Locator {
        return this.nodeInfo.locator(`xpath=.//div[normalize-space()="${title}"]/following-sibling::div[1]`);
    }
}
