export interface Rule {
    type?: 'boolean' | 'integer' | 'reference' | 'string';
    required?: boolean;
    enum?: string[];
    dependsOn?: string;
    choices?: Record<string, string[]>;
}
export type Contract = Record<string, Rule>;
const record = (v: unknown): v is Record<string, unknown> => v !== null && typeof v === 'object' && !Array.isArray(v);
const strings = (v: unknown): v is string[] => Array.isArray(v) && v.every(s => typeof s === 'string');

// null distinguishes a malformed declaration from an unconstrained Job.
export function parseContract(annotations?: Record<string, string>, declared?: Set<string>): Contract | null {
    const raw = annotations?.['workflows.argoproj.io/parameter-contract'];
    if (raw === undefined) return {};
    try {
        const rules: unknown = JSON.parse(raw);
        if (!record(rules)) return null;
        for (const [name, rule] of Object.entries(rules)) {
            if (!name || (declared && !declared.has(name)) || !record(rule)) return null;
            if (Object.keys(rule).some(k => !['type', 'required', 'enum', 'dependsOn', 'choices'].includes(k))) return null;
            if ('type' in rule && (typeof rule.type !== 'string' || !['string', 'integer', 'boolean', 'reference'].includes(rule.type))) return null;
            if ('required' in rule && typeof rule.required !== 'boolean') return null;
            if ('enum' in rule && !strings(rule.enum)) return null;
            if (rule.type === 'reference' && (!strings(rule.enum) || !rule.enum.length)) return null;
            if ('dependsOn' in rule || 'choices' in rule) {
                if (typeof rule.dependsOn !== 'string' || !rule.dependsOn || (declared && !declared.has(rule.dependsOn))) return null;
                if (!record(rule.choices) || !Object.values(rule.choices).every(strings)) return null;
            }
        }
        const contract = rules as Contract;
        const checked = new Set<string>();
        for (const name of Object.keys(contract)) {
            const visiting = new Set<string>();
            for (let key = name; key && !checked.has(key); key = contract[key]?.dependsOn) {
                if (visiting.has(key)) return null;
                visiting.add(key);
            }
            visiting.forEach(k => checked.add(k));
        }
        return contract;
    } catch {
        return null;
    }
}
export function choices(rule: Rule, values: Record<string, string>) {
    if (!rule) return undefined;
    let result = rule.type === 'boolean' ? ['true', 'false'] : Array.isArray(rule.enum) ? rule.enum : undefined;
    if (rule.dependsOn) {
        const dependent = rule.choices?.[values[rule.dependsOn]];
        result = Array.isArray(dependent) ? dependent : [];
    }
    return result?.filter(
        value =>
            typeof value === 'string' && (!rule.enum || (Array.isArray(rule.enum) && rule.enum.includes(value))) && (rule.type !== 'boolean' || ['true', 'false'].includes(value))
    );
}
export function validateAnswers(contract: Contract, answers: string[]) {
    const values: Record<string, string> = {};
    for (const pair of answers) {
        const index = pair.indexOf('=');
        if (index === -1) {
            values[pair] = '';
        } else {
            values[pair.slice(0, index)] = pair.slice(index + 1);
        }
    }
    for (const [name, rule] of Object.entries(contract)) {
        const value = values[name];
        if (!value) {
            if (rule?.required) throw new Error('Enter a value for ' + name + '.');
            continue;
        }
        if (rule.type === 'integer') {
            if (!/^[+-]?\d+$/.test(value)) throw new Error('Enter an integer for ' + name + '.');
            const integer = BigInt(value);
            if (integer < -9223372036854775808n || integer > 9223372036854775807n) throw new Error('Enter a signed 64-bit integer for ' + name + '.');
        }
        const allowed = choices(rule, values);
        if (allowed && !allowed.includes(value)) throw new Error('Select a permitted value for ' + name + '.');
    }
}
