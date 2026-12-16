import {Checkbox} from 'argo-ui/src/components/checkbox';
import * as React from 'react';

import {Select} from '../shared/components/accessible-select';
import {NumberInput} from '../shared/components/number-input';
import {TextInput} from '../shared/components/text-input';
import {ConcurrencyPolicy, CronWorkflowSpec} from '../shared/models';
import {ScheduleValidator} from './schedule-validator';

export function CronWorkflowSpecEditor({onChange, spec}: {spec: CronWorkflowSpec; onChange: (spec: CronWorkflowSpec) => void}) {
    const safeSpec = spec || ({schedules: []} as CronWorkflowSpec);
    const schedules = safeSpec.schedules || [];
    return (
        <div className='white-box'>
            <div className='white-box__details'>
                <div className='row white-box__details-row'>
                    <div className='columns small-3'>Schedules</div>
                    <div className='columns small-9'>
                        {schedules.map((schedule, index) => (
                            <React.Fragment key={index}>
                                <div style={{display: 'flex', alignItems: 'center', gap: 4}}>
                                    <TextInput
                                        ariaLabel={`Schedule ${index + 1}`}
                                        value={schedule}
                                        onChange={newSchedule => onChange({...safeSpec, schedules: updateScheduleAtIndex(schedules, index, newSchedule)})}
                                    />
                                    <button
                                        type='button'
                                        className='argo-button argo-button--base-o'
                                        aria-label={`Remove schedule ${index + 1}`}
                                        onClick={() => onChange({...safeSpec, schedules: removeScheduleAtIndex(schedules, index)})}>
                                        <i className='fa fa-times' aria-hidden='true' />
                                    </button>
                                </div>
                                <ScheduleValidator schedule={schedule} />
                            </React.Fragment>
                        ))}
                        <button
                            type='button'
                            className='argo-button argo-button--base-o'
                            aria-label='Add schedule'
                            onClick={() => onChange({...safeSpec, schedules: [...schedules, '* * * * *']})}>
                            <i className='fa fa-plus' aria-hidden='true' /> Add schedule
                        </button>
                    </div>
                </div>
                <div className='row white-box__details-row'>
                    <div className='columns small-3'>When</div>
                    <div className='columns small-9'>
                        <TextInput ariaLabel='When' value={safeSpec.when || ''} onChange={newCondition => onChange({...safeSpec, when: newCondition})} />
                    </div>
                </div>
                <div className='row white-box__details-row'>
                    <div className='columns small-3'>Timezone</div>
                    <div className='columns small-9'>
                        <TextInput
                            ariaLabel='Timezone'
                            value={safeSpec.timezone || ''}
                            onChange={timezone => onChange({...safeSpec, timezone: timezone === '' ? undefined : timezone})}
                        />
                    </div>
                </div>
                <div className='row white-box__details-row'>
                    <div className='columns small-3'>Concurrency Policy</div>
                    <div className='columns small-9' style={{lineHeight: '30px'}}>
                        <Select
                            placeholder='Select concurrency policy'
                            options={['Allow', 'Forbid', 'Replace']}
                            value={safeSpec.concurrencyPolicy}
                            onChange={x =>
                                onChange({
                                    ...safeSpec,
                                    concurrencyPolicy: x.value as ConcurrencyPolicy
                                })
                            }
                        />
                    </div>
                </div>
                <div className='row white-box__details-row'>
                    <div className='columns small-3'>Starting Deadline Seconds</div>
                    <div className='columns small-9'>
                        <NumberInput
                            value={safeSpec.startingDeadlineSeconds}
                            onChange={startingDeadlineSeconds =>
                                onChange({
                                    ...safeSpec,
                                    startingDeadlineSeconds
                                })
                            }
                        />
                    </div>
                </div>
                <div className='row white-box__details-row'>
                    <div className='columns small-3'>Successful Runs History Limit</div>
                    <div className='columns small-9'>
                        <NumberInput
                            value={safeSpec.successfulJobsHistoryLimit}
                            onChange={successfulJobsHistoryLimit =>
                                onChange({
                                    ...safeSpec,
                                    successfulJobsHistoryLimit
                                })
                            }
                        />
                    </div>
                </div>
                <div className='row white-box__details-row'>
                    <div className='columns small-3'>Failed Runs History Limit</div>
                    <div className='columns small-9'>
                        <NumberInput
                            value={safeSpec.failedJobsHistoryLimit}
                            onChange={failedJobsHistoryLimit =>
                                onChange({
                                    ...safeSpec,
                                    failedJobsHistoryLimit
                                })
                            }
                        />
                    </div>
                </div>
                <div className='row white-box__details-row'>
                    <div className='columns small-3'>Suspended</div>
                    <div className='columns small-9'>
                        <Checkbox checked={safeSpec.suspend} onChange={suspend => onChange({...safeSpec, suspend})} />
                    </div>
                </div>
            </div>
        </div>
    );
}

function updateScheduleAtIndex(schedules: string[], index: number, newSchedule: string): string[] {
    const newSchedules = [...schedules];
    newSchedules[index] = newSchedule;

    return newSchedules;
}

function removeScheduleAtIndex(schedules: string[], index: number): string[] {
    return schedules.filter((_, i) => i !== index);
}
