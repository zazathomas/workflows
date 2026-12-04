import type * as React from 'react';

/**
 * True when a key event belongs to an IME composition: the Enter that commits
 * a Chinese/Japanese/Korean candidate, for example, rather than a submit.
 * Safari reports the committing keydown with `keyCode` 229 instead of
 * `isComposing`, so both are checked.
 */
export function isComposing(event: React.KeyboardEvent | KeyboardEvent): boolean {
    const native = 'nativeEvent' in event ? event.nativeEvent : event;
    return native.isComposing || native.keyCode === 229;
}

/** An Enter press that should act (submit, add), not one that commits IME text. */
export function isActionEnter(event: React.KeyboardEvent | KeyboardEvent): boolean {
    return event.key === 'Enter' && !isComposing(event);
}
