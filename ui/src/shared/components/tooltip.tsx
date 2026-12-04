import {Tooltip as ArgoTooltip} from 'argo-ui/src/components/tooltip/tooltip';
import React from 'react';

type TooltipProps = React.ComponentProps<typeof ArgoTooltip>;

// Same chunk as the other markdown renderer, so markdown loads once for both.
const LazyTooltipMarkdown = React.lazy(() => import(/* webpackChunkName: "react-markdown-plus-gfm" */ './_tooltip-markdown'));

// eslint-disable-next-line react/prop-types
export function Tooltip({content, ...props}: TooltipProps) {
    const isMarkdown = typeof content === 'string';
    const renderedContent = isMarkdown ? (
        // The raw text stands in while the markdown renderer loads.
        <React.Suspense fallback={<span>{content as string}</span>}>
            <LazyTooltipMarkdown markdown={content as string} />
        </React.Suspense>
    ) : (
        content
    );
    // `boundary` is the tippy v5 (Popper 1) top-level API; on a v6 bump this
    // moves into `popperOptions` and 'viewport' is no longer a valid value.
    return <ArgoTooltip content={renderedContent} maxWidth={isMarkdown ? '50vw' : undefined} boundary='viewport' {...props} />;
}
