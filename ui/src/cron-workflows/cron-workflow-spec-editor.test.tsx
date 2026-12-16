import {fireEvent, render, screen} from '@testing-library/react';
import React from 'react';

import {CronWorkflowSpec} from '../shared/models';
import {CronWorkflowSpecEditor} from './cron-workflow-spec-editor';
import {ScheduleValidator} from './schedule-validator';

const baseSpec: CronWorkflowSpec = {
    schedules: ['* * * * *'],
    workflowSpec: {
        entrypoint: 'main',
        templates: [{name: 'main', container: {name: 'main', image: 'argoproj/argosay:v2', command: ['cowsay']}}]
    }
};

describe('CronWorkflowSpecEditor', () => {
    it('does not display NaN when startingDeadlineSeconds is undefined', () => {
        render(<CronWorkflowSpecEditor spec={baseSpec} onChange={() => undefined} />);
        const inputs = screen.getAllByRole('textbox');
        inputs.forEach(input => {
            expect(input).not.toHaveValue('NaN');
        });
    });

    it('does not display NaN when numeric fields are explicitly undefined', () => {
        const spec: CronWorkflowSpec = {
            ...baseSpec,
            startingDeadlineSeconds: undefined,
            successfulJobsHistoryLimit: undefined,
            failedJobsHistoryLimit: undefined
        };
        render(<CronWorkflowSpecEditor spec={spec} onChange={() => undefined} />);
        const inputs = screen.getAllByRole('textbox');
        inputs.forEach(input => {
            expect(input).not.toHaveValue('NaN');
        });
    });

    it('displays numeric values correctly when set', () => {
        const spec: CronWorkflowSpec = {
            ...baseSpec,
            startingDeadlineSeconds: 60,
            successfulJobsHistoryLimit: 3,
            failedJobsHistoryLimit: 1
        };
        render(<CronWorkflowSpecEditor spec={spec} onChange={() => undefined} />);
        expect(screen.getByDisplayValue('60')).toBeInTheDocument();
        expect(screen.getByDisplayValue('3')).toBeInTheDocument();
        expect(screen.getByDisplayValue('1')).toBeInTheDocument();
    });

    it('calls onChange with undefined when a numeric field is cleared', () => {
        const handleChange = jest.fn();
        const spec: CronWorkflowSpec = {
            ...baseSpec,
            startingDeadlineSeconds: 60
        };
        render(<CronWorkflowSpecEditor spec={spec} onChange={handleChange} />);
        const input = screen.getByDisplayValue('60');
        fireEvent.change(input, {target: {value: ''}});
        expect(handleChange).toHaveBeenCalledWith(expect.objectContaining({startingDeadlineSeconds: undefined}));
    });

    it('calls onChange with parsed number when a valid value is entered', () => {
        const handleChange = jest.fn();
        const spec: CronWorkflowSpec = {
            ...baseSpec,
            successfulJobsHistoryLimit: 3
        };
        render(<CronWorkflowSpecEditor spec={spec} onChange={handleChange} />);
        const input = screen.getByDisplayValue('3');
        fireEvent.change(input, {target: {value: '5'}});
        expect(handleChange).toHaveBeenCalledWith(expect.objectContaining({successfulJobsHistoryLimit: 5}));
    });

    it('adds and removes schedules', () => {
        const handleChange = jest.fn();
        const spec: CronWorkflowSpec = {...baseSpec, schedules: ['* * * * *', '0 0 * * *']};
        render(<CronWorkflowSpecEditor spec={spec} onChange={handleChange} />);

        fireEvent.click(screen.getByRole('button', {name: 'Add schedule'}));
        expect(handleChange).toHaveBeenLastCalledWith(expect.objectContaining({schedules: ['* * * * *', '0 0 * * *', '* * * * *']}));

        handleChange.mockClear();
        fireEvent.click(screen.getByRole('button', {name: 'Remove schedule 1'}));
        expect(handleChange).toHaveBeenLastCalledWith(expect.objectContaining({schedules: ['0 0 * * *']}));
    });

    it('guards a missing schedules list and can add one', () => {
        const handleChange = jest.fn();
        const spec = {...baseSpec, schedules: undefined} as unknown as CronWorkflowSpec;
        render(<CronWorkflowSpecEditor spec={spec} onChange={handleChange} />);
        expect(screen.queryByLabelText('Schedule 1')).not.toBeInTheDocument();

        fireEvent.click(screen.getByRole('button', {name: 'Add schedule'}));
        expect(handleChange).toHaveBeenLastCalledWith(expect.objectContaining({schedules: ['* * * * *']}));
    });

    it('renders multiple schedules without React key warnings', () => {
        const consoleError = jest.spyOn(console, 'error').mockImplementation(() => undefined);
        const spec: CronWorkflowSpec = {...baseSpec, schedules: ['* * * * *', '0 0 * * *']};
        render(<CronWorkflowSpecEditor spec={spec} onChange={() => undefined} />);
        const keyWarning = consoleError.mock.calls.some(args => String(args[0]).includes('unique "key"'));
        consoleError.mockRestore();
        expect(keyWarning).toBe(false);
    });

    it('normalizes an empty timezone to undefined', () => {
        const handleChange = jest.fn();
        const spec: CronWorkflowSpec = {...baseSpec, timezone: 'UTC'};
        render(<CronWorkflowSpecEditor spec={spec} onChange={handleChange} />);
        fireEvent.change(screen.getByLabelText('Timezone'), {target: {value: ''}});
        expect(handleChange).toHaveBeenLastCalledWith(expect.objectContaining({timezone: undefined}));
    });
});

describe('ScheduleValidator', () => {
    it('normalizes surrounding and repeated whitespace', () => {
        render(<ScheduleValidator schedule='  0   *  * * *  ' />);
        expect(screen.queryByText(/Schedule maybe invalid/)).not.toBeInTheDocument();
    });

    it.each(['@hourly', '@daily'])('accepts the %s descriptor', schedule => {
        render(<ScheduleValidator schedule={schedule} />);
        expect(screen.queryByText(/Schedule maybe invalid/)).not.toBeInTheDocument();
    });

    it('rejects schedules with the wrong number of fields', () => {
        render(<ScheduleValidator schedule='* * * * * *' />);
        expect(screen.getByText(/cron schedules must consist of 5 values only/)).toBeInTheDocument();
    });

    it('shows a readable warning for invalid schedules without throwing', () => {
        render(<ScheduleValidator schedule='61 * * * *' />);
        expect(screen.getByText(/Schedule maybe invalid/)).toBeInTheDocument();
    });
});
