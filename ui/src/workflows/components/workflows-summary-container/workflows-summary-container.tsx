import * as React from 'react';

import {Tooltip} from '../../../shared/components/tooltip';
import {Workflow, WorkflowPhase} from '../../../shared/models';

import './workflows-summary-container.scss';

type ReduceReturnType = Record<string, number>;

export function WorkflowsSummaryContainer(props: {workflows: Workflow[]; selectedPhases?: WorkflowPhase[]; onSelectPhase?: (phase: WorkflowPhase) => void}) {
    const wfSummary = (props.workflows || []).reduce<ReduceReturnType>((summary, workflow) => {
        const phase = workflow.status.phase;
        summary[phase] = (summary[phase] || 0) + 1;
        return summary;
    }, {});

    const phases: Array<{name: WorkflowPhase; className: string; icon: string}> = [
        {name: 'Running', className: 'running', icon: 'fa-sync-alt'},
        {name: 'Pending', className: 'pending', icon: 'fa-clock'},
        {name: 'Succeeded', className: 'succeeded', icon: 'fa-check-circle'},
        {name: 'Failed', className: 'failed', icon: 'fa-times-circle'},
        {name: 'Error', className: 'error', icon: 'fa-exclamation-circle'}
    ];

    return (
        <section className='wf-summary-container' aria-labelledby='workflow-summary-heading'>
            <div className='wf-summary-container__header'>
                <h2 id='workflow-summary-heading' className='wf-summary-container__title'>
                    Runs summary{' '}
                    <Tooltip content='Only runs in view are summarized'>
                        <button type='button' className='wf-summary-container__info' aria-label='Only runs in view are summarized'>
                            <i className='fa fa-info-circle' aria-hidden='true' />
                        </button>
                    </Tooltip>
                </h2>
            </div>
            <div className='wf-summary-container__metrics' role='group' aria-label='Run counts by phase'>
                {phases.map(phase => {
                    const count = wfSummary[phase.name] || 0;
                    const selected = (props.selectedPhases || []).includes(phase.name);
                    return (
                        <button
                            key={phase.name}
                            type='button'
                            className={`wf-summary-container__metric wf-summary-container__metric--${phase.className}${selected ? ' wf-summary-container__metric--active' : ''}`}
                            onClick={() => props.onSelectPhase?.(phase.name)}
                            aria-pressed={selected}>
                            <span className='wf-summary-container__metric-top'>
                                <span className='wf-summary-container__phase'>{phase.name}</span>
                                <i className={`fa ${phase.icon} wf-summary-container__icon`} aria-hidden='true' />
                            </span>
                            <strong className='wf-summary-container__value'>{count}</strong>
                            {/* Hidden text rather than aria-label: the accessible name then
                                contains the visible phase and count verbatim (WCAG 2.5.3). */}
                            <span className='modern-visually-hidden'>{selected ? ' — clear this filter' : ` — filter to ${phase.name}`}</span>
                        </button>
                    );
                })}
            </div>
        </section>
    );
}
