import {act, fireEvent, render} from '@testing-library/react';
import {createMemoryHistory} from 'history';
import * as React from 'react';

import {ModernLayout} from './modern-layout';

type ChangeListener = (event: {matches: boolean}) => void;

/** Emulate `matchMedia` for the given matching queries; returns a way to flip one. */
function mockMatchMedia(matching: string[]) {
    const listeners = new Map<string, Set<ChangeListener>>();
    const state = new Map<string, boolean>();
    window.matchMedia = ((query: string) => {
        if (!state.has(query)) state.set(query, matching.includes(query));
        if (!listeners.has(query)) listeners.set(query, new Set());
        return {
            get matches() {
                return state.get(query);
            },
            media: query,
            addEventListener: (_type: string, listener: ChangeListener) => listeners.get(query).add(listener),
            removeEventListener: (_type: string, listener: ChangeListener) => listeners.get(query).delete(listener)
        };
    }) as unknown as typeof window.matchMedia;
    return (query: string, matches: boolean) => {
        state.set(query, matches);
        listeners.get(query)?.forEach(listener => listener({matches}));
    };
}

describe('ModernLayout', () => {
    const originalMatchMedia = window.matchMedia;

    beforeEach(() => {
        window.localStorage.clear();
        document.body.className = '';
        document.documentElement.className = '';
    });

    afterEach(() => {
        window.matchMedia = originalMatchMedia;
    });

    it('renders accessible navigation and defaults to dark mode, persisting the theme choice', () => {
        const history = createMemoryHistory({initialEntries: ['/workflows']});
        const {getByRole} = render(
            <ModernLayout history={history} navItems={[{path: '/workflows', iconClassName: 'fa fa-stream', title: 'Workflows'}]}>
                <div>content</div>
            </ModernLayout>
        );

        expect(getByRole('navigation', {name: 'Primary navigation'})).toBeInTheDocument();
        expect(getByRole('link', {name: 'Workflows'})).toHaveAttribute('aria-current', 'page');

        const themeButton = getByRole('button', {name: /^Switch to light mode/});
        expect(getByRole('navigation', {name: 'Primary navigation'})).toContainElement(themeButton);
        expect(themeButton.closest('.modern-layout__footer')).not.toBeNull();
        expect(themeButton).toHaveClass('modern-layout__theme-toggle--on');
        expect(themeButton.querySelector('.modern-layout__theme-switch')).toBeInTheDocument();
        expect(document.body).toHaveClass('modern-theme-dark');

        fireEvent.click(themeButton);

        expect(getByRole('button', {name: /^Switch to dark mode/})).not.toHaveClass('modern-layout__theme-toggle--on');
        expect(window.localStorage.getItem('argo-ui-theme')).toBe('light');
        expect(document.body).not.toHaveClass('modern-theme-dark');
    });

    it('expands navigation only through the footer control', () => {
        const history = createMemoryHistory({initialEntries: ['/workflows']});
        const {container, getByRole} = render(
            <ModernLayout
                history={history}
                navItems={[
                    {path: '/workflows', iconClassName: 'fa fa-stream', title: 'Workflows'},
                    {path: '/templates', iconClassName: 'fa fa-window-maximize', title: 'Templates'}
                ]}>
                <div>content</div>
            </ModernLayout>
        );

        const navigation = getByRole('navigation', {name: 'Primary navigation'});
        fireEvent.mouseEnter(navigation);
        expect(container.querySelector('.modern-layout')).not.toHaveClass('modern-layout--expanded');
        fireEvent.mouseEnter(getByRole('link', {name: 'Workflows'}));
        expect(getByRole('tooltip', {name: 'Workflows'})).toBeInTheDocument();
        fireEvent.mouseLeave(getByRole('link', {name: 'Workflows'}));
        expect(container.querySelector('[role="tooltip"]')).not.toBeInTheDocument();
        fireEvent.click(getByRole('button', {name: 'Expand navigation'}));
        expect(container.querySelector('.modern-layout')).toHaveClass('modern-layout--expanded');
        expect(window.localStorage.getItem('argo-ui-navigation-expanded')).toBe('true');
        fireEvent.click(getByRole('link', {name: 'Templates'}));
        expect(history.location.pathname).toBe('/templates');
        expect(container.querySelector('.modern-layout')).toHaveClass('modern-layout--expanded');
        fireEvent.click(getByRole('button', {name: 'Collapse navigation'}));
        expect(container.querySelector('.modern-layout')).not.toHaveClass('modern-layout--expanded');
    });

    it('marks the nav item carrying an attention dot only', () => {
        const history = createMemoryHistory({initialEntries: ['/workflows']});
        const {getByRole} = render(
            <ModernLayout
                history={history}
                navItems={[
                    {path: '/workflows', iconClassName: 'fa fa-stream', title: 'Runs', attention: true},
                    {path: '/schedules', iconClassName: 'fa fa-clock', title: 'Schedules'}
                ]}>
                <div>content</div>
            </ModernLayout>
        );

        // The dot rides the Runs item's icon; the other items stay clean.
        expect(getByRole('link', {name: 'Runs'})).toHaveClass('has-attention');
        expect(getByRole('link', {name: 'Runs'}).querySelector('i')).not.toBeNull();
        expect(getByRole('link', {name: 'Schedules'})).not.toHaveClass('has-attention');
    });

    it('keeps expansion controlled while preserving mobile keyboard behavior', () => {
        mockMatchMedia(['(max-width: 640px)']);
        const history = createMemoryHistory({initialEntries: ['/workflows']});
        const {container, getByRole} = render(
            <ModernLayout history={history} navItems={[{path: '/workflows', iconClassName: 'fa fa-stream', title: 'Workflows'}]}>
                <div>content</div>
            </ModernLayout>
        );

        const navigation = getByRole('navigation', {name: 'Primary navigation'});
        const workflowLink = getByRole('link', {name: 'Workflows'});
        fireEvent.focus(workflowLink);
        expect(container.querySelector('.modern-layout')).not.toHaveClass('modern-layout--expanded');
        fireEvent.blur(workflowLink, {relatedTarget: document.body});
        expect(container.querySelector('.modern-layout')).not.toHaveClass('modern-layout--expanded');

        const menuButton = getByRole('button', {name: 'Open navigation'});
        menuButton.focus();
        fireEvent.click(menuButton);
        expect(menuButton).toHaveAttribute('aria-expanded', 'true');
        expect(navigation).toContainElement(document.activeElement as HTMLElement);
        // While open, the drawer is a modal dialog and the page behind it is inert.
        expect(navigation).toHaveAttribute('role', 'dialog');
        expect(navigation).toHaveAttribute('aria-modal', 'true');
        expect(container.querySelector('main').inert).toBe(true);
        expect(document.body.style.overflow).toBe('');
        fireEvent.keyDown(document, {key: 'Escape'});
        expect(navigation).not.toHaveAttribute('role');
        expect(container.querySelector('main').inert).toBe(false);
        expect(menuButton).toHaveAttribute('aria-expanded', 'false');
        expect(document.activeElement).toBe(menuButton);
    });

    it('moves keyboard focus to the main content from the skip link', () => {
        const history = createMemoryHistory({initialEntries: ['/workflows']});
        const {getByRole} = render(
            <ModernLayout history={history} navItems={[{path: '/workflows', iconClassName: 'fa fa-stream', title: 'Workflows'}]}>
                <div>content</div>
            </ModernLayout>
        );

        const skipLink = getByRole('link', {name: 'Skip to main content'});
        fireEvent.click(skipLink);

        expect(document.activeElement).toBe(getByRole('main'));
    });

    it('renders navigation entries as links that route in-app on a plain click', () => {
        const history = createMemoryHistory({initialEntries: ['/workflows']});
        const {getByRole} = render(
            <ModernLayout
                history={history}
                navItems={[
                    {path: '/workflows', iconClassName: 'fa fa-stream', title: 'Workflows'},
                    {path: '/templates', iconClassName: 'fa fa-window-maximize', title: 'Templates'}
                ]}>
                <div>content</div>
            </ModernLayout>
        );

        const templates = getByRole('link', {name: 'Templates'});
        expect(templates).toHaveAttribute('href', '/templates');
        // A modified click (new tab) is left to the browser.
        fireEvent.click(templates, {ctrlKey: true});
        expect(history.location.pathname).toBe('/workflows');
        fireEvent.click(templates);
        expect(history.location.pathname).toBe('/templates');
    });

    it('follows the operating system theme until the user picks one', () => {
        const setQuery = mockMatchMedia([]);
        const history = createMemoryHistory({initialEntries: ['/workflows']});
        const {getByRole} = render(
            <ModernLayout history={history} navItems={[{path: '/workflows', iconClassName: 'fa fa-stream', title: 'Workflows'}]}>
                <div>content</div>
            </ModernLayout>
        );

        expect(document.documentElement).toHaveClass('theme-dark');
        // Nothing is stored until the user makes a choice.
        expect(window.localStorage.getItem('argo-ui-theme')).toBeNull();
        act(() => setQuery('(prefers-color-scheme: light)', true));
        expect(document.documentElement).toHaveClass('theme-light');

        // Choosing the opposite of the system theme stores an override...
        fireEvent.click(getByRole('button', {name: /^Switch to dark mode/}));
        expect(window.localStorage.getItem('argo-ui-theme')).toBe('dark');
        act(() => setQuery('(prefers-color-scheme: light)', false));
        act(() => setQuery('(prefers-color-scheme: light)', true));
        expect(document.documentElement).toHaveClass('theme-dark');

        // ...and choosing the system theme again clears it.
        fireEvent.click(getByRole('button', {name: /^Switch to light mode/}));
        expect(window.localStorage.getItem('argo-ui-theme')).toBeNull();
        expect(document.documentElement).toHaveClass('theme-light');
    });
});
