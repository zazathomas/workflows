import {History, Location} from 'history';
import {useRef} from 'react';

export function useQueryParams(history: History, set: (p: URLSearchParams) => void): () => void {
    const setRef = useRef(set);
    setRef.current = set;
    return () => {
        // make sure we return the clean-up func to prevent memory leak warnings
        let active = true;
        const notify = (location: Location) => {
            if (active) {
                setRef.current(new URLSearchParams(location.search));
            }
        };
        if (history.location) {
            notify(history.location);
        }
        const unlisten = history.listen(notify);
        return () => {
            active = false;
            unlisten();
        };
    };
}
