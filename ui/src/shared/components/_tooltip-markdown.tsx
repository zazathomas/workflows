// Loaded lazily by ./tooltip.tsx: react-markdown and the remark plugins are
// large, and a tooltip's markdown is only needed once a tooltip renders.
import React from 'react';
import ReactMarkdown from 'react-markdown';
import remarkBreaks from 'remark-breaks';
import remarkGfm from 'remark-gfm';

import {openLinkWithKey} from './links';

function NestedAnchor(props: React.ComponentProps<'a'>) {
    return (
        <a
            {...props}
            onClick={ev => {
                ev.preventDefault();
                // eslint-disable-next-line react/prop-types
                if (props.href) {
                    openLinkWithKey(props.href); // eslint-disable-line react/prop-types
                }
            }}
        />
    );
}

export default function TooltipMarkdown({markdown}: {markdown: string}) {
    return (
        <ReactMarkdown components={{a: NestedAnchor}} remarkPlugins={[remarkGfm, remarkBreaks]}>
            {markdown}
        </ReactMarkdown>
    );
}
