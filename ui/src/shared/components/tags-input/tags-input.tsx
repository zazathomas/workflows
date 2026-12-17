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
    const selectDuringKeyDown = useRef(false);
    const sublistRequest = useRef(0);
    const tags = props.tags || [];

    const [input, setInput] = useState('');
    const [focused, setFocused] = useState(false);
    const [subTags, setSubTags] = useState<string[]>([]);
    const [subTagsActive, setSubTagsActive] = useState(false);

    function setTags(nextTags: string[]) {
        props.onChange(nextTags);
        setTimeout(() => autoCompleteRef.current?.refresh());
    }

    function onInputKeyDown(e: React.KeyboardEvent<HTMLInputElement>, selectionHandled: boolean) {
        const composing = isComposing(e);
        if (e.key === 'Backspace' && !composing && tags.length > 0 && input === '') {
            setTags(tags.slice(0, tags.length - 1));
        }
        if (e.key === 'Enter' && !composing && !selectionHandled) {
            if (input && tags.indexOf(input) === -1) {
                e.preventDefault();
                setInput('');
                setSubTags([]);
                setSubTagsActive(false);
                setTags(tags.concat(input));
            }
        }
    }

    return (
        <div className={classNames('tags-input argo-field', {'tags-input--focused': focused || !!input})} onClick={() => inputRef.current?.focus()}>
            {tags.length > 0 ? (
                tags.map((tag, i) => (
                    <span className='tags-input__tag' key={tag} title={tag}>
                        {tag}{' '}
                        <button
                            type='button'
                            className='tags-input__remove'
                            aria-label={`Remove ${tag}`}
                            onClick={e => {
                                setTags([...tags.slice(0, i), ...tags.slice(i + 1)]);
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
                onChange={e => {
                    sublistRequest.current++;
                    setInput(e.target.value);
                }}
                onSelect={async value => {
                    selectDuringKeyDown.current = true;
                    if (props.sublistQuery != null && !subTagsActive) {
                        const requestId = ++sublistRequest.current;
                        setInput('');
                        setSubTagsActive(true);
                        try {
                            const newSubTags = await props.sublistQuery(value);
                            if (requestId !== sublistRequest.current) {
                                return;
                            }
                            setSubTags(newSubTags || []);
                        } catch {
                            if (requestId === sublistRequest.current) {
                                setSubTagsActive(false);
                                setSubTags([]);
                            }
                        }
                    } else {
                        sublistRequest.current++;
                        if (tags.indexOf(value) === -1) {
                            setInput('');
                            setSubTags([]);
                            setTags(tags.concat(value));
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
                            sublistRequest.current++;
                            setSubTagsActive(false);
                            setSubTags([]);
                            inputProps.onBlur?.(e);
                            setFocused(false);
                        }}
                        onKeyDown={e => {
                            selectDuringKeyDown.current = false;
                            inputProps.onKeyDown?.(e);
                            const selectionHandled = selectDuringKeyDown.current;
                            selectDuringKeyDown.current = false;
                            onInputKeyDown(e, selectionHandled);
                        }}
                    />
                )}
            />
        </div>
    );
}
