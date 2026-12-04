declare let SYSTEM_INFO: {version: string};

declare module 'swagger-ui-react/swagger-ui.css';

// Intl.DurationFormat is Baseline (2025-03) but TypeScript 5.8 ships no
// declaration for it yet. Callers feature-detect before constructing it.
declare namespace Intl {
    interface DurationFormatOptions {
        style?: 'long' | 'short' | 'narrow' | 'digital';
        secondsDisplay?: 'always' | 'auto';
    }

    interface DurationInput {
        days?: number;
        hours?: number;
        minutes?: number;
        seconds?: number;
    }

    class DurationFormat {
        constructor(locales?: string | string[], options?: DurationFormatOptions);
        format(duration: DurationInput): string;
    }
}
