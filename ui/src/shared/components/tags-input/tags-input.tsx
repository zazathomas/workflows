import {Autocomplete, AutocompleteApi, AutocompleteOption} from 'argo-ui/src/components/autocomplete/autocomplete';
import classNames from 'classnames';
import * as React from 'react';
import {useRef, useState} from 'react';

import {isComposing} from '../../ime';

import './tags-input.scss';

interface TagsInputProps {
    tags: string[];
    autocomplete?: (AutocompleteOption | string)[];
    sublistQuery?: (key: string) => Promise<any>;
    onChange: (tags: string[]) => void;
    placeholder?: string;
    ariaLabel?: string;
    id?: string;
}

export function TagsInput(props: TagsInputProps) {
    const inputRef = useRef<HTMLInputElement>(null);
    const autoCompleteRef = useRef<AutocompleteApi>(null);
    // The keyup after an IME commit no longer reports the composition, so the
    // keydown records it for the keyup to skip.
    const composingEnter = useRef(false);

    const [input, setInput] = useState('');
    const [focused, setFocused] = useState(false);
    const [subTags, setSubTags] = useState<string[]>([]);
    const [subTagsActive, setSubTagsActive] = useState(false);

    function setTags(tags: string[]) {
        props.onChange(tags);
        setTimeout(() => autoCompleteRef.current?.refresh());
    }

    function onInputKeyDown(e: React.KeyboardEvent<HTMLInputElement>) {
        const composing = isComposing(e);
        if (e.key === 'Enter') {
            composingEnter.current = composing;
        }
        if (e.key === 'Backspace' && !composing && props.tags.length > 0 && input === '') {
            setTags(props.tags.slice(0, props.tags.length - 1));
        }
    }

    // Free text becomes a tag on keyup, after the autocomplete's own keydown
    // handling has had the chance to pick a highlighted suggestion instead.
    function onInputKeyUp(e: React.KeyboardEvent<HTMLInputElement>) {
        const committedIme = composingEnter.current;
        composingEnter.current = false;
        if (e.key === 'Enter' && !committedIme && input && props.tags.indexOf(input) === -1) {
            setInput('');
            setTags(props.tags.concat(input));
        }
    }

    return (
        <div className={classNames('tags-input argo-field', {'tags-input--focused': focused || !!input})} onClick={() => inputRef.current?.focus()}>
            {props.tags ? (
                props.tags.map((tag, i) => (
                    <span className='tags-input__tag' key={tag} title={tag}>
                        {tag}{' '}
                        <button
                            type='button'
                            className='tags-input__remove'
                            aria-label={`Remove ${tag}`}
                            onClick={e => {
                                setTags([...props.tags.slice(0, i), ...props.tags.slice(i + 1)]);
                                e.stopPropagation();
                            }}>
                            <i className='fa fa-times' aria-hidden='true' />
                        </button>
                    </span>
                ))
            ) : (
                <span />
            )}
            <Autocomplete
                filterSuggestions={true}
                autoCompleteRef={ref => (autoCompleteRef.current = ref)}
                value={input}
                items={subTagsActive ? subTags : props.autocomplete}
                onChange={e => setInput(e.target.value)}
                onSelect={async value => {
                    if (props.sublistQuery != null && !subTagsActive) {
                        setSubTagsActive(true);
                        const newSubTags = await props.sublistQuery(value);
                        setSubTags(newSubTags || []);
                    } else {
                        if (props.tags.indexOf(value) === -1) {
                            setInput('');
                            setSubTags([]);
                            setTags(props.tags.concat(value));
                        }
                        setSubTagsActive(false);
                    }
                }}
                renderInput={inputProps => (
                    <input
                        {...inputProps}
                        aria-label={props.ariaLabel}
                        id={props.id}
                        placeholder={props.placeholder}
                        ref={ref => {
                            inputRef.current = ref;
                            if (typeof inputProps.ref === 'function') {
                                inputProps.ref(ref);
                            }
                        }}
                        onFocus={e => {
                            inputProps.onFocus?.(e);
                            setFocused(true);
                        }}
                        onBlur={e => {
                            inputProps.onBlur?.(e);
                            setFocused(false);
                        }}
                        onKeyDown={e => {
                            onInputKeyDown(e);
                            inputProps.onKeyDown?.(e);
                        }}
                        onKeyUp={e => {
                            onInputKeyUp(e);
                            inputProps.onKeyUp?.(e);
                        }}
                    />
                )}
            />
        </div>
    );
}
