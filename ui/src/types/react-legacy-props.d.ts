// The pinned argo-ui sources still extend `React.Props`, which @types/react 18
// removed. Restore its shape so those components keep accepting `children`.
// Remove this file once argo-ui stops extending React.Props.
import 'react';

declare module 'react' {
    // eslint-disable-next-line @typescript-eslint/no-unused-vars
    interface Props<T> {
        children?: ReactNode;
        key?: Key;
    }
}
