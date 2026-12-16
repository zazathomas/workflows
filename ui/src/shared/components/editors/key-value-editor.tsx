import * as React from 'react';
import {useState} from 'react';

import {ANNOTATION_DESCRIPTION, ANNOTATION_TITLE} from '../../annotations';
import {isActionEnter} from '../../ime';
import {SuspenseReactMarkdownGfm} from '../suspense-react-markdown-gfm';
import {TextInput} from '../text-input';

require('./key-value-editor.scss');

interface KeyValues {
    [key: string]: string;
}

interface KeyValueEditorProps {
    keyValues: KeyValues;
    onChange: (value: KeyValues) => void;
    hide?: (key: string) => boolean;
    source?: string;
}

export function KeyValueEditor({onChange, keyValues = {}, hide, source}: KeyValueEditorProps) {
    const [name, setName] = useState('');
    const [value, setValue] = useState('');

    function deleteItem(k: string) {
        const next = {...keyValues};
        delete next[k];
        onChange(next);
    }
    function addItem() {
        if (!name) {
            return;
        }
        onChange({...keyValues, [name]: value});
        setName('');
        setValue('');
    }

    return (
        <>
            {Object.entries(keyValues)
                .filter(([k]) => hide === undefined || !hide(k))
                .map(([k, v]) => (
                    <div className='row white-box__details-row' key={k}>
                        <div className='columns small-4'>{k}</div>
                        <div className='columns small-6 markdown-rows-name'>
                            {source == 'annotations' && [ANNOTATION_DESCRIPTION, ANNOTATION_TITLE].indexOf(k) !== -1 ? <SuspenseReactMarkdownGfm markdown={v} /> : v}
                        </div>
                        <div className='columns small-2'>
                            <button type='button' aria-label={`Remove ${k}`} onClick={() => deleteItem(k)}>
                                <i className='fa fa-times-circle' aria-hidden='true' />
                            </button>
                        </div>
                    </div>
                ))}
            <div
                className='row white-box__details-row'
                onKeyDown={e => {
                    if (isActionEnter(e)) {
                        e.preventDefault();
                        addItem();
                    }
                }}>
                <div className='columns small-4'>
                    <TextInput value={name} onChange={setName} placeholder='Name...' ariaLabel='New entry name' />
                </div>
                <div className='columns small-6'>
                    <TextInput value={value} onChange={setValue} placeholder='Value...' ariaLabel='New entry value' />
                </div>
                <div className='columns small-2'>
                    <button type='button' aria-label='Add entry' onClick={() => addItem()}>
                        <i className='fa fa-plus-circle' aria-hidden='true' />
                    </button>
                </div>
            </div>
        </>
    );
}
