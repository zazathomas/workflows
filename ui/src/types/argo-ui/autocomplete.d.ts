// Type-only stand-in for argo-ui/src/components/autocomplete/autocomplete,
// mapped in tsconfig.json `paths`. The pinned source assigns the non-standard
// `autocomplete = 'no-autocomplete'`, which TypeScript 5's DOM types reject, so
// type checking reads this declaration instead. Webpack and Jest still load the
// real module. Keep the exports in step with the pinned argo-ui SHA.
import * as React from 'react';

export interface AutocompleteApi {
    refresh(): any;
}

export interface AutocompleteOption {
    value: string;
    label?: string;
}

export interface AutocompleteProps {
    items: (AutocompleteOption | string)[];
    value?: string;
    inputProps?: React.HTMLProps<HTMLInputElement>;
    wrapperProps?: React.HTMLProps<HTMLDivElement>;
    renderInput?: (props: React.HTMLProps<HTMLInputElement>) => React.ReactNode;
    renderItem?: (item: AutocompleteOption) => React.ReactNode;
    onChange?: (e: React.ChangeEvent<HTMLInputElement>, value: string) => void;
    onSelect?: (value: string, item: any) => void;
    autoCompleteRef?: (api: AutocompleteApi) => any;
    filterSuggestions?: boolean;
    qeid?: string;
    autoHighlight?: boolean;
}

export declare const Autocomplete: (props: AutocompleteProps) => React.JSX.Element;
