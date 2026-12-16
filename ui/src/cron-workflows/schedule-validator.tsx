import x from 'cronstrue';
import * as React from 'react';

import {SuccessIcon, WarningIcon} from '../shared/components/fa-icons';

const CRON_DESCRIPTOR = /^@(yearly|annually|monthly|weekly|daily|midnight|hourly)$/i;

export function ScheduleValidator({schedule}: {schedule: string}) {
    try {
        const normalized = (schedule || '').trim();
        if (!normalized) {
            throw new Error('schedule is empty');
        }
        if (!CRON_DESCRIPTOR.test(normalized)) {
            const fields = normalized.split(/\s+/);
            if (fields.length !== 5) {
                throw new Error('cron schedules must consist of 5 values only');
            }
        }
        return (
            <span>
                <SuccessIcon /> {x.toString(normalized)}
            </span>
        );
    } catch (e) {
        const message = e instanceof Error ? e.message : String(e);
        return (
            <span>
                <WarningIcon /> Schedule maybe invalid: {message}
            </span>
        );
    }
}
