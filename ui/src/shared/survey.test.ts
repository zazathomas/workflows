import {ANNOTATION_SURVEY} from './annotations';
import {formatMultiSelectAnswer, parseMultiSelectAnswer, parseSurvey, surveyDefaults, validateSurveyAnswer} from './survey';

describe('survey', () => {
    it('returns no questions without the annotation', () => {
        expect(parseSurvey(undefined)).toEqual([]);
        expect(parseSurvey({})).toEqual([]);
        expect(parseSurvey({[ANNOTATION_SURVEY]: 'not json'})).toEqual([]);
        expect(parseSurvey({[ANNOTATION_SURVEY]: '{"name": "object-not-array"}'})).toEqual([]);
    });

    it('parses questions and applies safe defaults', () => {
        const questions = parseSurvey({
            [ANNOTATION_SURVEY]: JSON.stringify([
                {name: 'environment', type: 'select', required: true, options: ['dev', 'prod']},
                {name: 'replicas', type: 'number', default: 3},
                {name: 'note', type: 'unknown-type'},
                {noName: true},
                'not an object'
            ])
        });
        expect(questions).toEqual([
            {name: 'environment', type: 'select', required: true, options: ['dev', 'prod'], prompt: true},
            {name: 'replicas', type: 'number', default: '3', prompt: true},
            {name: 'note', type: 'text', prompt: true}
        ]);
    });

    it('keeps later questions when names collide', () => {
        const questions = parseSurvey({[ANNOTATION_SURVEY]: JSON.stringify([{name: 'a'}, {name: 'a', type: 'number'}])});
        expect(questions).toHaveLength(1);
        expect(questions[0].type).toBe('number');
    });

    it('collects declared defaults', () => {
        const defaults = surveyDefaults(parseSurvey({[ANNOTATION_SURVEY]: JSON.stringify([{name: 'a', default: 'x'}, {name: 'b'}])}));
        expect(defaults).toEqual({a: 'x'});
    });

    describe('validateSurveyAnswer', () => {
        it('requires required answers', () => {
            const question = {name: 'env', type: 'select' as const, required: true};
            expect(validateSurveyAnswer(question, undefined)).toBe('env is required');
            expect(validateSurveyAnswer(question, '')).toBe('env is required');
            expect(validateSurveyAnswer(question, 'dev')).toBeUndefined();
        });

        it('allows empty optional answers', () => {
            expect(validateSurveyAnswer({name: 'env', type: 'text'}, '')).toBeUndefined();
        });

        it('checks numbers strictly', () => {
            const question = {name: 'replicas', type: 'number' as const};
            expect(validateSurveyAnswer(question, 'three')).toBe('replicas must be a number');
            expect(validateSurveyAnswer(question, '3')).toBeUndefined();
            expect(validateSurveyAnswer(question, '-2.5')).toBeUndefined();
            expect(validateSurveyAnswer(question, '1e3')).toBeUndefined();
            for (const invalid of ['   ', 'Infinity', 'NaN', '0x10', '1e999', ' 3', '3 ']) {
                expect(validateSurveyAnswer(question, invalid)).toBe('replicas must be a number');
            }
        });

        it('validates select and multiselect options', () => {
            const select = {name: 'env', type: 'select' as const, options: ['dev', 'prod']};
            expect(validateSurveyAnswer(select, 'dev')).toBeUndefined();
            expect(validateSurveyAnswer(select, 'staging')).toBe('env must be one of: dev, prod');
            expect(validateSurveyAnswer({name: 'env', type: 'select', options: []}, 'dev')).toBe('env must be one of: ');
            const multi = {name: 'tags', type: 'multiselect' as const, options: ['a', 'b', 'c']};
            expect(validateSurveyAnswer(multi, 'a,b')).toBeUndefined();
            expect(validateSurveyAnswer(multi, 'a,missing')).toBe('tags must be one of: a, b, c');
            expect(validateSurveyAnswer(multi, ',')).toBe('tags must be one of: a, b, c');
        });

        it('handles commas in multiselect options', () => {
            const question = {name: 'tags', type: 'multiselect' as const, options: ['a,b', 'c']};
            const encoded = formatMultiSelectAnswer(['a,b', 'c'], question.options);
            expect(encoded).toBe(JSON.stringify(['a,b', 'c']));
            expect(parseMultiSelectAnswer(encoded, question.options)).toEqual(['a,b', 'c']);
            expect(validateSurveyAnswer(question, encoded)).toBeUndefined();
            expect(validateSurveyAnswer(question, 'a,b')).toBeUndefined();
            expect(formatMultiSelectAnswer([], question.options)).toBe('');
            expect(validateSurveyAnswer(question, formatMultiSelectAnswer([], question.options))).toBeUndefined();
            expect(validateSurveyAnswer({...question, required: true}, formatMultiSelectAnswer([], question.options))).toBe('tags is required');
            expect(formatMultiSelectAnswer(['a', 'b'], ['a', 'b'])).toBe('a,b');
            expect(parseMultiSelectAnswer('a,b', ['a', 'b'])).toEqual(['a', 'b']);
        });

        it('accepts an explicit false boolean answer', () => {
            const required = {name: 'publish', type: 'boolean' as const, required: true};
            expect(validateSurveyAnswer(required, 'false')).toBeUndefined();
            expect(validateSurveyAnswer(required, 'true')).toBeUndefined();
            expect(validateSurveyAnswer(required, '')).toBe('publish is required');
            expect(validateSurveyAnswer(required, 'yes')).toBe('publish must be true or false');
        });

        it('checks patterns', () => {
            expect(validateSurveyAnswer({name: 'id', type: 'text', pattern: '^[a-z]+$'}, 'ABC')).toBe('id must match ^[a-z]+$');
            expect(validateSurveyAnswer({name: 'id', type: 'text', pattern: '^[a-z]+$'}, 'abc')).toBeUndefined();
        });

        it('does not block on an invalid pattern', () => {
            expect(validateSurveyAnswer({name: 'id', type: 'text', pattern: '('}, 'anything')).toBeUndefined();
        });

        it('prefers the label in messages', () => {
            expect(validateSurveyAnswer({name: 'id', label: 'Identifier', type: 'text', required: true}, '')).toBe('Identifier is required');
        });
    });
});
