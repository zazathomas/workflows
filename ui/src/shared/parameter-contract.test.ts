import {readFileSync} from 'fs';
import {join} from 'path';

import {choices, parseContract, validateAnswers} from './parameter-contract';

const cases: {name: string; rules: unknown; answers: string[]; valid: boolean}[] = JSON.parse(readFileSync(join(__dirname, 'parameter-contract-cases.json'), 'utf8'));

test.each(cases)('parameter contract: $name', ({rules, answers, valid}) => {
    const contract = parseContract({'workflows.argoproj.io/parameter-contract': JSON.stringify(rules)}, new Set(['x', 'parent']));
    const validate = () => {
        if (!contract) throw new Error('invalid');
        validateAnswers(contract, answers);
    };
    if (valid) expect(validate).not.toThrow();
    else expect(validate).toThrow();
});

test('contract selectors enforce local choices without remote suggestions or value disclosure', () => {
    const contract = parseContract({
        'workflows.argoproj.io/parameter-contract': JSON.stringify({
            enabled: {type: 'boolean', required: true},
            count: {type: 'integer'},
            zone: {dependsOn: 'region', choices: {eu: ['a'], us: ['b']}}
        })
    });
    expect(choices(contract.enabled, {})).toEqual(['true', 'false']);
    expect(choices(contract.zone, {region: 'eu'})).toEqual(['a']);
    expect(() => validateAnswers(contract, ['enabled=true', 'region=us', 'zone=a'])).toThrow('Select a permitted value for zone.');
    expect(() => validateAnswers(contract, ['enabled=false', 'count=private-marker'])).toThrow('Enter an integer for count.');
    expect(() => validateAnswers(contract, [])).toThrow('Enter a value for enabled.');
    expect(() => validateAnswers(contract, ['enabled=false', 'count=-2', 'region=us', 'zone=b'])).not.toThrow();
    expect(() => validateAnswers(parseContract(), ['region=free-text'])).not.toThrow();
});

test('validateAnswers handles answers without an equals sign safely', () => {
    const contract = parseContract({
        'workflows.argoproj.io/parameter-contract': JSON.stringify({
            fo: {enum: ['foo'], required: true},
            flag: {type: 'boolean'}
        })
    });
    expect(() => validateAnswers(contract, ['foo'])).toThrow('Enter a value for fo.');
    expect(() => validateAnswers(contract, ['fo=foo', 'flag'])).not.toThrow();
    expect(() => validateAnswers(contract, ['fo=foo', 'flag'])).not.toThrow();
    expect(() => validateAnswers(contract, ['fo=foo', 'flag=maybe'])).toThrow('Select a permitted value for flag.');
});
