import {useEffect, useState} from 'react';

/** Tracks whether the browser tab is currently visible so polling/streams pause in background tabs. */
export function usePageVisible(): boolean {
    const [visible, setVisible] = useState(() => (typeof document === 'undefined' ? true : document.visibilityState !== 'hidden'));

    useEffect(() => {
        if (typeof document === 'undefined') {
            return;
        }
        const onChange = () => setVisible(document.visibilityState !== 'hidden');
        document.addEventListener('visibilitychange', onChange);
        return () => document.removeEventListener('visibilitychange', onChange);
    }, []);

    return visible;
}
