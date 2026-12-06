import {render, screen, within} from '@testing-library/react';
import {createMemoryHistory} from 'history';
import React from 'react';
import {Route, Router} from 'react-router-dom';

import {Context} from '../shared/context';
import {ClusterWorkflowTemplate} from '../shared/models';
import {services} from '../shared/services';
import {ClusterWorkflowTemplateList} from './cluster-workflow-template-list';

// The create panel mounts a Monaco editor and the rows render markdown; both
// load lazily, which is not what these tests are about.
jest.mock('../shared/components/suspense-monaco-editor', () => ({
    // eslint-disable-next-line react/display-name, @typescript-eslint/no-unused-vars
    SuspenseMonacoEditor: (): null => null
}));
jest.mock('../shared/components/suspense-react-markdown-gfm', () => ({
    // eslint-disable-next-line react/display-name, @typescript-eslint/no-unused-vars
    SuspenseReactMarkdownGfm: (props: {markdown: string}): React.ReactNode => <span>{props.markdown}</span>
}));

const sharedJob: ClusterWorkflowTemplate = {
    apiVersion: 'argoproj.io/v1alpha1',
    kind: 'ClusterWorkflowTemplate',
    metadata: {name: 'shared-job'},
    spec: {templates: []}
};

function renderList() {
    jest.spyOn(services.info, 'collectEvent').mockResolvedValue(undefined as never);
    const history = createMemoryHistory({initialEntries: ['/cluster-workflow-templates']});
    return render(
        <Router history={history}>
            <Context.Provider value={{popup: {confirm: jest.fn()}, notifications: {show: jest.fn()}, navigation: {goto: jest.fn()}} as any}>
                <Route component={ClusterWorkflowTemplateList} />
            </Context.Provider>
        </Router>
    );
}

afterEach(() => {
    jest.restoreAllMocks();
});

describe('ClusterWorkflowTemplateList', () => {
    it('opens with a hero band that counts the templates, above a flat divided-row table', async () => {
        jest.spyOn(services.clusterWorkflowTemplate, 'list').mockResolvedValue([sharedJob, {...sharedJob, metadata: {name: 'nightly-cleanup'}}]);
        const {container} = renderList();

        const table = await screen.findByRole('table', {name: 'Cluster workflow templates'});
        const hero = container.querySelector('.page-hero') as HTMLElement;
        expect(within(hero).getByRole('heading', {level: 1})).toHaveTextContent('Cluster Workflow Templates');
        expect(within(hero).getByText('2 templates')).toHaveClass('page-hero__pill');

        expect(table).toHaveClass('argo-table-list');
        expect(table.closest('.cluster-workflow-templates-list')).not.toBeNull();
        const headers = within(table).getAllByRole('columnheader');
        expect(headers.map(header => header.textContent?.trim() || header.getAttribute('aria-label'))).toEqual(['Template type', 'NAME', 'CREATED']);
        const rows = within(table).getAllByRole('rowheader');
        expect(rows).toHaveLength(2);
        expect(within(rows[0]).getByRole('link', {name: 'shared-job'})).toHaveAttribute('href', '/cluster-workflow-templates/shared-job');
        expect(within(rows[1]).getByRole('link', {name: 'nightly-cleanup'})).toHaveAttribute('href', '/cluster-workflow-templates/nightly-cleanup');
    });

    it('words the count pill for a single template', async () => {
        jest.spyOn(services.clusterWorkflowTemplate, 'list').mockResolvedValue([sharedJob]);
        renderList();

        expect(await screen.findByText('1 template')).toHaveClass('page-hero__pill');
    });

    it('shows no count while the templates are still loading', () => {
        jest.spyOn(services.clusterWorkflowTemplate, 'list').mockReturnValue(new Promise(() => undefined));
        renderList();

        expect(screen.getByRole('heading', {level: 1})).toHaveTextContent('Cluster Workflow Templates');
        expect(document.querySelector('.page-hero__pill')).toBeNull();
        expect(screen.queryByRole('table')).toBeNull();
    });
});
