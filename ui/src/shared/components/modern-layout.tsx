import {History} from 'history';
import * as React from 'react';
import {useEffect, useRef, useState} from 'react';

import {uiUrl} from '../base';
import {useColorTheme} from '../use-color-theme';

import './modern-layout.scss';

export interface ModernLayoutNavItem {
    path: string;
    iconClassName: string;
    title: string;
    group?: string;
    activePaths?: string[];
    /** Live badge count shown on the item; hidden when undefined or zero. */
    badgeCount?: number;
    /** Attention dot: a small amber marker on the icon when the area needs attention. */
    attention?: boolean;
}

export interface ModernLayoutProps {
    navItems: Array<ModernLayoutNavItem>;
    version?: () => React.ReactElement | null;
    navBarStyle?: {backgroundColor?: string};
    history: History;
    userName?: string;
    children?: React.ReactNode;
}

const NAV_STORAGE_KEY = 'argo-ui-navigation-expanded';

/** True for a plain primary click, the only kind a link should handle in-app. */
function isPlainLeftClick(event: React.MouseEvent) {
    return event.button === 0 && !event.metaKey && !event.ctrlKey && !event.shiftKey && !event.altKey;
}

function isActiveRoute(locationPath: string, path: string) {
    return locationPath === path || locationPath.startsWith(`${path}/`);
}

function getInitialNavigationState() {
    const stored = window.localStorage.getItem(NAV_STORAGE_KEY);
    if (stored === 'true' || stored === 'false') {
        return stored === 'true';
    }
    return window.matchMedia?.('(min-width: 1280px)').matches ?? false;
}

export function ModernLayout(props: ModernLayoutProps) {
    const [locationPath, setLocationPath] = useState(props.history.location.pathname);
    const {theme, toggleTheme} = useColorTheme();
    const [expanded, setExpanded] = useState(getInitialNavigationState);
    const [mobileOpen, setMobileOpen] = useState(false);
    const [isMobile, setIsMobile] = useState(() => window.matchMedia?.('(max-width: 640px)').matches ?? false);
    const [hoveredItem, setHoveredItem] = useState<{title: string; top: number}>();
    const mobileMenuRef = useRef<HTMLButtonElement>(null);
    const navRef = useRef<HTMLElement>(null);
    const mainRef = useRef<HTMLElement>(null);
    const skipLinkRef = useRef<HTMLAnchorElement>(null);
    const tooltipRef = useRef<HTMLDivElement>(null);

    useEffect(() => props.history.listen(location => setLocationPath(location.pathname)), [props.history]);

    useEffect(() => {
        const query = window.matchMedia?.('(max-width: 640px)');
        if (!query) {
            return;
        }
        const update = () => setIsMobile(query.matches);
        update();
        query.addEventListener?.('change', update);
        return () => query.removeEventListener?.('change', update);
    }, []);

    useEffect(() => {
        window.localStorage.setItem(NAV_STORAGE_KEY, String(expanded));
    }, [expanded]);

    // The mobile drawer is the same element as the desktop sidebar, so it cannot
    // be a <dialog>. While it is open it behaves as a modal dialog: it carries
    // role="dialog" and aria-modal, and the page behind it is inert (out of the
    // tab order and the accessibility tree). The page is not scroll-locked with
    // `overflow: hidden` on <body>; the drawer contains its own scrolling.
    const drawerOpen = isMobile && mobileOpen;
    useEffect(() => {
        if (!drawerOpen) {
            return;
        }

        const previouslyFocused = document.activeElement as HTMLElement | null;
        navRef.current?.querySelector<HTMLElement>('a[href], button:not([disabled])')?.focus();

        const background = [mainRef.current, skipLinkRef.current].filter(Boolean) as HTMLElement[];
        background.forEach(element => (element.inert = true));

        const handleKeyDown = (event: KeyboardEvent) => {
            if (event.key === 'Escape') {
                event.preventDefault();
                setMobileOpen(false);
                setExpanded(false);
            }
        };
        document.addEventListener('keydown', handleKeyDown);

        return () => {
            document.removeEventListener('keydown', handleKeyDown);
            background.forEach(element => (element.inert = false));
            if (previouslyFocused && document.contains(previouslyFocused) && !navRef.current?.contains(previouslyFocused)) {
                previouslyFocused.focus();
            } else {
                mobileMenuRef.current?.focus();
            }
        };
    }, [drawerOpen]);

    // A drawer that is still open when the viewport grows becomes the sidebar again.
    useEffect(() => {
        if (!isMobile && mobileOpen) {
            setMobileOpen(false);
        }
    }, [isMobile, mobileOpen]);

    // The collapsed-nav label sits in the top layer, so no ancestor's overflow
    // or stacking context can clip or cover it.
    useEffect(() => {
        const tooltip = tooltipRef.current;
        if (tooltip && typeof tooltip.showPopover === 'function' && !tooltip.matches(':popover-open')) {
            tooltip.showPopover();
        }
    }, [hoveredItem]);

    useEffect(() => {
        // The root element carries the theme so `color-scheme` resolves for the
        // viewport scrollbar and native controls; `<body>` keeps the marker the
        // token layer also matches for portals. `index.html` sets the root class
        // before first paint, this keeps it in step with the toggle.
        const root = document.documentElement;
        root.classList.toggle('theme-dark', theme === 'dark');
        root.classList.toggle('theme-light', theme !== 'dark');
        document.body.classList.toggle('modern-theme-dark', theme === 'dark');
    }, [theme]);

    const navExpanded = mobileOpen || (!isMobile && expanded);
    const rootClassName = ['modern-layout', `theme-${theme}`, navExpanded ? 'modern-layout--expanded' : ''].filter(Boolean).join(' ');
    const navStyle = props.navBarStyle?.backgroundColor ? ({'--modern-nav-accent': props.navBarStyle.backgroundColor} as React.CSSProperties) : undefined;
    const versionContent = props.version?.();
    const homePath = props.navItems[0]?.path ?? uiUrl('workflows');

    function closeMobileNavigation() {
        setMobileOpen(false);
    }

    function toggleNavigation() {
        if (mobileOpen) {
            closeMobileNavigation();
            return;
        }
        setExpanded(value => !value);
    }

    function navigate(path: string) {
        props.history.push(path);
        closeMobileNavigation();
        (document.activeElement as HTMLElement | null)?.blur();
    }

    // Nav entries are real links, so open-in-new-tab, middle click and copy
    // link work; a plain left click still routes in-app without a reload.
    function onNavLinkClick(event: React.MouseEvent<HTMLAnchorElement>, path: string) {
        if (!isPlainLeftClick(event)) {
            return;
        }
        event.preventDefault();
        navigate(path);
    }

    return (
        <div className={rootClassName}>
            <a
                ref={skipLinkRef}
                className='modern-layout__skip-link'
                href='#main-content'
                onClick={event => {
                    event.preventDefault();
                    document.getElementById('main-content')?.focus();
                }}>
                Skip to main content
            </a>
            <button
                ref={mobileMenuRef}
                className='modern-layout__mobile-menu'
                aria-label={mobileOpen ? 'Close navigation' : 'Open navigation'}
                aria-expanded={mobileOpen}
                aria-controls='modern-layout-navigation'
                onClick={() => (mobileOpen ? closeMobileNavigation() : setMobileOpen(true))}>
                <i className={`fa ${mobileOpen ? 'fa-times' : 'fa-bars'}`} aria-hidden='true' />
            </button>
            {mobileOpen && <button className='modern-layout__scrim' aria-label='Close navigation' onClick={closeMobileNavigation} />}
            <nav
                ref={navRef}
                id='modern-layout-navigation'
                className='modern-layout__nav'
                style={navStyle}
                aria-label='Primary navigation'
                role={drawerOpen ? 'dialog' : undefined}
                aria-modal={drawerOpen ? true : undefined}>
                <a
                    className='modern-layout__brand'
                    href={homePath}
                    // Named by its own content (product name + version) so the
                    // accessible name contains the visible text (WCAG 2.5.3).
                    title={`Go to ${props.navItems[0]?.title || 'Workflows'} home`}
                    onClick={event => onNavLinkClick(event, homePath)}>
                    <img src='assets/images/logo.png' alt='workflows' width={38} height={38} />
                    <div className='modern-layout__brand-copy'>
                        <span className='modern-layout__brand-title'>workflows</span>
                        {versionContent && <span className='modern-layout__version'>{versionContent}</span>}
                    </div>
                </a>
                <div className='modern-layout__items'>
                    {props.navItems.map((item, index) => {
                        const active = [item.path, ...(item.activePaths || [])].some(path => isActiveRoute(locationPath, path));
                        return (
                            <React.Fragment key={item.path + item.title}>
                                {(index === 0 || props.navItems[index - 1].group !== item.group) && <div className='modern-layout__section-label'>{item.group || 'Overview'}</div>}
                                <a
                                    href={item.path}
                                    className={`modern-layout__item ${active ? 'active' : ''} ${item.attention ? 'has-attention' : ''}`}
                                    aria-label={item.title}
                                    aria-current={active ? 'page' : undefined}
                                    onMouseEnter={event => {
                                        if (!navExpanded) {
                                            const rect = event.currentTarget.getBoundingClientRect();
                                            setHoveredItem({title: item.badgeCount ? `${item.title} (${item.badgeCount})` : item.title, top: rect.top + rect.height / 2});
                                        }
                                    }}
                                    onMouseLeave={() => setHoveredItem(undefined)}
                                    onFocus={event => {
                                        if (!navExpanded) {
                                            const rect = event.currentTarget.getBoundingClientRect();
                                            setHoveredItem({title: item.title, top: rect.top + rect.height / 2});
                                        }
                                    }}
                                    onBlur={() => setHoveredItem(undefined)}
                                    onClick={event => onNavLinkClick(event, item.path)}>
                                    <i className={item.iconClassName} aria-hidden='true' />
                                    <span>{item.title}</span>
                                    {item.badgeCount !== undefined && item.badgeCount > 0 && (
                                        <span className='modern-layout__item-badge' aria-label={`${item.badgeCount} pending ${item.title.toLowerCase()}`}>
                                            {item.badgeCount > 99 ? '99+' : item.badgeCount}
                                        </span>
                                    )}
                                </a>
                            </React.Fragment>
                        );
                    })}
                </div>
                <div className='modern-layout__footer'>
                    <button
                        className={`modern-layout__theme-toggle ${theme === 'dark' ? 'modern-layout__theme-toggle--on' : ''}`}
                        type='button'
                        title={`Switch to ${theme === 'dark' ? 'light' : 'dark'} mode`}
                        aria-label={`Switch to ${theme === 'dark' ? 'light' : 'dark'} mode, currently ${theme === 'dark' ? 'Dark mode' : 'Light mode'}`}
                        aria-pressed={theme === 'dark'}
                        onClick={toggleTheme}>
                        <span className='modern-layout__theme-label'>{theme === 'dark' ? 'Dark mode' : 'Light mode'}</span>
                        <span className='modern-layout__theme-switch' aria-hidden='true'>
                            <span className='modern-layout__theme-thumb'>
                                <i className={`fa ${theme === 'dark' ? 'fa-moon' : 'fa-sun'}`} />
                            </span>
                        </span>
                    </button>
                    <div className='modern-layout__account'>
                        <i className='fa fa-user-circle' aria-hidden='true' />
                        <span className='modern-layout__account-note'>{props.userName || 'Argo user'}</span>
                        <button
                            className='modern-layout__collapse'
                            type='button'
                            title={navExpanded ? 'Collapse navigation' : 'Expand navigation'}
                            aria-label={navExpanded ? 'Collapse navigation' : 'Expand navigation'}
                            aria-expanded={navExpanded}
                            onClick={toggleNavigation}>
                            <i className={`fa ${navExpanded ? 'fa-angle-left' : 'fa-angle-right'}`} aria-hidden='true' />
                        </button>
                    </div>
                </div>
            </nav>
            {hoveredItem && !navExpanded && (
                <div ref={tooltipRef} className='modern-layout__item-tooltip' role='tooltip' style={{top: hoveredItem.top}} {...({popover: 'manual'} as Record<string, string>)}>
                    {hoveredItem.title}
                </div>
            )}
            <main ref={mainRef} id='main-content' className='modern-layout__content' tabIndex={-1}>
                {props.children}
            </main>
        </div>
    );
}
