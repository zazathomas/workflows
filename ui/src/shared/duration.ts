import * as models from './models';

type DurationUnit = 'days' | 'hours' | 'minutes' | 'seconds';

const UNIT_SECONDS: [DurationUnit, number, string][] = [
    ['days', 86400, 'd'],
    ['hours', 3600, 'h'],
    ['minutes', 60, 'm'],
    ['seconds', 1, 's']
];

let narrowFormatter: Intl.DurationFormat | null | undefined;

// Intl.DurationFormat localises the units ("1h 2m", "1 Std., 2 Min."). It is
// Baseline since 2025-03, so older browsers keep the compact "1h2m" form.
function getNarrowFormatter(): Intl.DurationFormat | null {
    if (narrowFormatter === undefined) {
        narrowFormatter = typeof Intl !== 'undefined' && 'DurationFormat' in Intl ? new Intl.DurationFormat(undefined, {style: 'narrow'}) : null;
    }
    return narrowFormatter;
}

/**
 * Format the given number of seconds as a short, localised duration such as "1h 2m".
 * @param seconds Number of seconds to format. Will be rounded to the nearest whole number.
 * @param sigfigs Level of significant figures to show.
 *  Here, a sigfig is one of days, hours, minutes, or seconds.
 *  Examples: 13h has one sigfig and 13h 22s has two sigfigs.
 */
export function formatDuration(seconds: number, sigfigs = 2) {
    let remainingSeconds = Math.abs(Math.round(seconds));
    const figs: [DurationUnit, number, string][] = [];
    for (const [unit, size, suffix] of UNIT_SECONDS) {
        const value = Math.floor(remainingSeconds / size);
        if (value > 0) {
            figs.push([unit, value, suffix]);
            remainingSeconds -= value * size;
        }
    }
    if (figs.length === 0) {
        figs.push(['seconds', 0, 's']);
    }
    const shown = figs.slice(0, Math.max(1, sigfigs));

    const formatter = getNarrowFormatter();
    if (formatter) {
        const duration: Intl.DurationInput = {};
        shown.forEach(([unit, value]) => (duration[unit] = value));
        const formatted = formatter.format(duration);
        // An all-zero duration formats to an empty string in "auto" display.
        if (formatted) {
            return formatted;
        }
    }
    return shown.map(([, value, suffix]) => value + suffix).join('');
}

export function denominator(resource: string) {
    switch (resource) {
        case 'memory':
            return '100Mi';
        case 'storage':
            return '10Gi';
        case 'ephemeral-storage':
            return '10Gi';
        default:
            return '1';
    }
}

export function wfDuration(status: models.WorkflowStatus) {
    if (!status.startedAt) {
        return 0;
    }
    return ((status.finishedAt ? new Date(status.finishedAt) : new Date()).getTime() - new Date(status.startedAt).getTime()) / 1000;
}

export function ago(date: Date) {
    const secondsAgo = (new Date().getTime() - date.getTime()) / 1000;
    const duration = formatDuration(secondsAgo);
    if (secondsAgo < 0) {
        return 'in ' + duration;
    } else {
        return duration + ' ago';
    }
}
