import * as React from 'react';

import {Tooltip} from '../../../shared/components/tooltip';
import {Workflow, WorkflowPhase} from '../../../shared/models';

import './workflows-summary-container.scss';

type ReduceReturnType = Record<string, number>;

interface SummaryPhase {
    name: WorkflowPhase;
    tone: 'running' | 'pending' | 'succeeded' | 'failed';
    icon: string;
}

// The five phases a run is summarised by. Failed and Error share the failed
// tint, as they do everywhere else status is coloured.
export const SUMMARY_PHASES: SummaryPhase[] = [
    {name: 'Running', tone: 'running', icon: 'fa-sync-alt'},
    {name: 'Pending', tone: 'pending', icon: 'fa-clock'},
    {name: 'Succeeded', tone: 'succeeded', icon: 'fa-check-circle'},
    {name: 'Failed', tone: 'failed', icon: 'fa-times-circle'},
    {name: 'Error', tone: 'failed', icon: 'fa-exclamation-circle'}
];

export function WorkflowsSummaryContainer(props: {workflows: Workflow[]; selectedPhases?: WorkflowPhase[]; onSelectPhase?: (phase: WorkflowPhase) => void}) {
    const wfSummary = (props.workflows || []).reduce<ReduceReturnType>((summary, workflow) => {
        const phase = workflow.status.phase;
        summary[phase] = (summary[phase] || 0) + 1;
        return summary;
    }, {});

    return (
        <section className='wf-summary-container' aria-labelledby='workflow-summary-heading'>
            <h2 id='workflow-summary-heading' className='wf-summary-container__title'>
                Runs summary{' '}
                <Tooltip content='Only runs in view are summarized'>
                    <button type='button' className='wf-summary-container__info' aria-label='Only runs in view are summarized'>
                        <i className='fa fa-info-circle' aria-hidden='true' />
                    </button>
                </Tooltip>
            </h2>
            <div className='wf-summary-container__metrics' role='group' aria-label='Run counts by phase'>
                {SUMMARY_PHASES.map(phase => {
                    const count = wfSummary[phase.name] || 0;
                    const selected = (props.selectedPhases || []).includes(phase.name);
                    return (
                        <button
                            key={phase.name}
                            type='button'
                            className={`wf-summary-container__metric wf-summary-container__metric--${phase.tone}${selected ? ' wf-summary-container__metric--active' : ''}`}
                            onClick={() => props.onSelectPhase?.(phase.name)}
                            aria-pressed={selected}>
                            <span className='wf-summary-container__icon-tile' aria-hidden='true'>
                                <i className={`fa ${phase.icon}`} />
                            </span>
                            <span className='wf-summary-container__stat'>
                                <span className='wf-summary-container__label'>{phase.name}</span>
                                <strong className='wf-summary-container__value'>{count}</strong>
                            </span>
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
