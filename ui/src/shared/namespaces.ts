const managedNamespaceKey = 'managedNamespace';
const userNamespaceKey = 'userNamespace';
const currentNamespaceKey = 'current_namespace';

// just a temp function, this gets set in app-router
let onNamespaceChange = (x: string) => x;
export function setOnNamespaceChange(f: any) {
    onNamespaceChange = f;
}

function fixLocalStorageString(x: string): string {
    // empty string is valid, so we cannot use `truthy`
    if (x == null || x == 'null' || x == 'undefined') {
        return undefined; // explicitly return undefined
    }
    return x;
}

function readLocalStorage(key: string): string | undefined {
    try {
        return fixLocalStorageString(localStorage.getItem(key));
    } catch {
        return undefined;
    }
}

function writeLocalStorage(key: string, value: string | null | undefined, allowEmpty = false) {
    try {
        if (allowEmpty ? value != null : Boolean(value)) {
            localStorage.setItem(key, value);
        } else {
            localStorage.removeItem(key);
        }
    } catch {
        // Browser storage may be unavailable (private browsing, disabled storage).
    }
}

export function setUserNamespace(value: string) {
    writeLocalStorage(userNamespaceKey, value);
}

function getUserNamespace() {
    return readLocalStorage(userNamespaceKey);
}

export function setManagedNamespace(value: string) {
    writeLocalStorage(managedNamespaceKey, value);
}

export function getManagedNamespace() {
    return readLocalStorage(managedNamespaceKey);
}

export function setCurrentNamespace(value: string) {
    // Empty string represents "All namespaces"; only null/undefined clears the stored preference.
    writeLocalStorage(currentNamespaceKey, value, true);
    onNamespaceChange(getCurrentNamespace());
}

export function getCurrentNamespace() {
    return getManagedNamespace() || (readLocalStorage(currentNamespaceKey) ?? getUserNamespace());
}

// return a namespace, favoring managed namespace when set
export function getNamespace(namespace: string) {
    return getManagedNamespace() || namespace;
}

// return a namespace, never return null/undefined/empty string, default to "default"
export function getNamespaceWithDefault(namespace: string) {
    return getManagedNamespace() || namespace || getCurrentNamespace() || getUserNamespace() || 'default';
}

// extract the unique, sorted set of namespaces present on a list of namespaced k8s objects
export function getUniqueNamespaces<T extends {metadata?: {namespace?: string}}>(items: T[] | null | undefined): string[] {
    if (!items) {
        return [];
    }
    const set = new Set<string>();
    for (const item of items) {
        if (item?.metadata?.namespace) {
            set.add(item.metadata.namespace);
        }
    }
    return Array.from(set).sort();
}
