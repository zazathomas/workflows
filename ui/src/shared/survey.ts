import {ANNOTATION_SURVEY} from './annotations';

/**
 * Launch-form (\"survey\") support: a Job template can declare a form of
 * questions in an annotation; the answers become workflow parameters when the
 * Job is run. Patterned after AWX surveys and Rundeck job options.
 *
 * Example annotation value:
 *
 * [
 *   {\"name\": \"environment\", \"label\": \"Environment\", \"type\": \"select\", \"required\": true, \"options\": [\"dev\", \"prod\"]},
 *   {\"name\": \"replicas\", \"type\": \"number\", \"default\": \"3\", \"help\": \"Number of replicas\"},
 *   {\"name\": \"note\", \"type\": \"textarea\"}
 * ]
 */

export const SURVEY_QUESTION_TYPES = ['text', 'textarea', 'number', 'boolean', 'select', 'multiselect', 'password'] as const;

export type SurveyQuestionType = (typeof SURVEY_QUESTION_TYPES)[number];

export interface SurveyQuestion {
    // The workflow parameter the answer is assigned to.
    name: string;
    // Display label; defaults to the name.
    label?: string;
    type: SurveyQuestionType;
    required?: boolean;
    // Default answer, used when the question is not prompted.
    default?: string;
    // Help text shown under the input.
    help?: string;
    // Choices for select/multiselect questions.
    options?: string[];
    // A regular expression the answer must match.
    pattern?: string;
    // When false the question is not asked; the default (if any) is used.
    prompt?: boolean;
}

const STRICT_DECIMAL = /^[+-]?(?:\d+(?:\.\d*)?|\.\d+)(?:[eE][+-]?\d+)?$/;

export function parseSurvey(annotations?: Record<string, string>): SurveyQuestion[] {
    const raw = annotations?.[ANNOTATION_SURVEY];
    if (!raw) {
        return [];
    }
    let parsed: unknown;
    try {
        parsed = JSON.parse(raw);
    } catch {
        return [];
    }
    if (!Array.isArray(parsed)) {
        return [];
    }
    const questions: SurveyQuestion[] = [];
    for (const entry of parsed) {
        if (typeof entry !== 'object' || entry === null) {
            continue;
        }
        const candidate = entry as Partial<SurveyQuestion>;
        if (!candidate.name || typeof candidate.name !== 'string') {
            continue;
        }
        const type = SURVEY_QUESTION_TYPES.includes(candidate.type as SurveyQuestionType) ? (candidate.type as SurveyQuestionType) : 'text';
        const question: SurveyQuestion = {name: candidate.name, type, prompt: candidate.prompt === undefined ? true : !!candidate.prompt};
        if (typeof candidate.label === 'string' && candidate.label) {
            question.label = candidate.label;
        }
        if (candidate.required !== undefined) {
            question.required = !!candidate.required;
        }
        if (candidate.default !== undefined && candidate.default !== null) {
            question.default = String(candidate.default);
        }
        if (typeof candidate.help === 'string' && candidate.help) {
            question.help = candidate.help;
        }
        if (Array.isArray(candidate.options)) {
            question.options = candidate.options.filter(option => typeof option === 'string');
        }
        if (typeof candidate.pattern === 'string' && candidate.pattern) {
            question.pattern = candidate.pattern;
        }
        questions.push(question);
    }
    // later questions win if names collide, matching how duplicate parameters behave
    const byName = new Map<string, SurveyQuestion>();
    for (const question of questions) {
        byName.set(question.name, question);
    }
    return Array.from(byName.values());
}

function optionsMayContainCommas(options?: string[]): boolean {
    return Array.isArray(options) && options.some(option => option.includes(','));
}

/**
 * Split a multiselect answer into selected options. Plain comma-separated
 * values remain supported for questions whose options contain no commas;
 * answers for options with commas are encoded as a JSON string array.
 */
export function parseMultiSelectAnswer(value: string, options?: string[]): string[] {
    if (!value) {
        return [];
    }
    if (optionsMayContainCommas(options)) {
        try {
            const parsed: unknown = JSON.parse(value);
            if (Array.isArray(parsed) && parsed.every(item => typeof item === 'string')) {
                return parsed;
            }
        } catch {
            // Fall back to plain comma-separated values below.
        }
        if (options?.includes(value)) {
            return [value];
        }
        const selected: string[] = [];
        let remaining = value;
        while (remaining) {
            const next = options?.find(option => option && remaining === option) || options?.find(option => option && remaining.startsWith(option + ','));
            if (!next) {
                break;
            }
            selected.push(next);
            remaining = remaining.slice(next.length + 1);
        }
        if (selected.length && !remaining) {
            return selected;
        }
    }
    return value.split(',').filter(Boolean);
}

/** Serialize multiselect choices, keeping plain comma-separated answers when unambiguous. */
export function formatMultiSelectAnswer(values: string[], options?: string[]): string {
    if (values.length === 0) {
        return '';
    }
    if (optionsMayContainCommas(options) || values.some(value => value.includes(','))) {
        return JSON.stringify(values);
    }
    return values.join(',');
}

/**
 * Validate an answer against a question. Returns an error message, or undefined
 * when the answer is acceptable.
 */
export function validateSurveyAnswer(question: SurveyQuestion, value?: string): string | undefined {
    const answer = value !== undefined && value !== null ? value : '';
    if (!answer) {
        return question.required ? `${questionLabel(question)} is required` : undefined;
    }
    if (question.type === 'number' && (!STRICT_DECIMAL.test(answer) || !Number.isFinite(Number(answer)))) {
        return `${questionLabel(question)} must be a number`;
    }
    if (question.type === 'boolean' && answer !== 'true' && answer !== 'false') {
        return `${questionLabel(question)} must be true or false`;
    }
    if (question.type === 'select' && Array.isArray(question.options) && !question.options.includes(answer)) {
        return `${questionLabel(question)} must be one of: ${question.options.join(', ')}`;
    }
    if (question.type === 'multiselect' && Array.isArray(question.options)) {
        const selected = parseMultiSelectAnswer(answer, question.options);
        if (!selected.length || selected.some(item => !question.options?.includes(item))) {
            return `${questionLabel(question)} must be one of: ${question.options.join(', ')}`;
        }
    }
    if (question.pattern) {
        try {
            if (!new RegExp(question.pattern).test(answer)) {
                return `${questionLabel(question)} must match ${question.pattern}`;
            }
        } catch {
            // an invalid pattern in the Job cannot be the user's fault; do not block the run
        }
    }
    return undefined;
}

/**
 * The default answers for a survey: the declared defaults, with unprompted
 * questions always using their default.
 */
export function surveyDefaults(questions: SurveyQuestion[]): Record<string, string> {
    const defaults: Record<string, string> = {};
    for (const question of questions) {
        if (question.default !== undefined) {
            defaults[question.name] = question.default;
        }
    }
    return defaults;
}

export function questionLabel(question: SurveyQuestion): string {
    return question.label || question.name;
}

/** True when every prompted question has a valid answer. */
export function surveyIsValid(questions: SurveyQuestion[], answers: Record<string, string>): boolean {
    return promptedQuestions(questions).every(question => validateSurveyAnswer(question, answers[question.name]) === undefined);
}

/** Questions that the user should be asked; unprompted questions use their default. */
export function promptedQuestions(questions: SurveyQuestion[]): SurveyQuestion[] {
    return questions.filter(question => question.prompt !== false);
}
