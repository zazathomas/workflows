// Type-only stand-in for argo-ui/src/components/sliding-panel/sliding-panel,
// mapped in tsconfig.json `paths`. The pinned source imports argo-ui/v2, whose
// components read an implicit `children` prop that @types/react 18 removed.
// Webpack and Jest still load the real module. Keep the props in step with the
// pinned argo-ui SHA.
import * as React from 'react';

export interface SlidingPanelProps {
    isShown?: boolean;
    isNarrow?: boolean;
    isMiddle?: boolean;
    hasNoPadding?: boolean;
    offCanvas?: boolean;
    hasCloseButton?: boolean;
    header?: React.ReactNode;
    footer?: React.ReactNode;
    onClose?: () => any;
    children?: React.ReactNode;
}

export declare const SlidingPanel: (props: SlidingPanelProps) => React.JSX.Element;
