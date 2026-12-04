import '@testing-library/jest-dom';

// Jest's jsdom environment does not expose `structuredClone`, which the app
// uses for plain-data copies of workflow parameters. Borrow Node's structured
// clone so tests copy the way a browser does rather than falling back to JSON
// semantics.
if (typeof (globalThis as {structuredClone?: unknown}).structuredClone !== 'function') {
    // eslint-disable-next-line @typescript-eslint/no-var-requires
    const {deserialize, serialize} = require('v8');
    (globalThis as {structuredClone?: unknown}).structuredClone = <T>(value: T): T => deserialize(serialize(value));
}
