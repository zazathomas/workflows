import * as React from 'react';
import {useEffect, useRef, useState} from 'react';

import {uiUrl, uiUrlWithParams} from '../../base';

import './artifacts-input.scss';

interface ArtifactsInputProps {
    namespace: string;
    workflowTemplateName: string;
    artifactName: string;
    onUploadStart?: () => void;
    onUploadComplete?: (response: ArtifactUploadResponse) => void;
    onError?: (error: Error) => void;
}

export interface ArtifactUploadResponse {
    name: string;
    key: string;
}

type UploadStatus = 'idle' | 'uploading' | 'success' | 'error';

function redirectToLoginOnUnauthorized() {
    if (!document.location.href.includes('login')) {
        const params = new URLSearchParams({
            redirect: document.location.pathname + document.location.search
        });
        document.location.href = uiUrlWithParams('login', params);
    }
}

export function ArtifactsInput({namespace, workflowTemplateName, artifactName, onUploadStart, onUploadComplete, onError}: ArtifactsInputProps) {
    const [status, setStatus] = useState<UploadStatus>('idle');
    const [progress, setProgress] = useState(0);
    const [fileName, setFileName] = useState<string | null>(null);
    const [errorMessage, setErrorMessage] = useState<string | null>(null);
    const fileInputRef = useRef<HTMLInputElement>(null);
    const xhrRef = useRef<XMLHttpRequest | null>(null);
    const uploadId = useRef(0);
    const [isDragging, setIsDragging] = useState(false);

    useEffect(
        () => () => {
            uploadId.current++;
            xhrRef.current?.abort?.();
            xhrRef.current = null;
        },
        []
    );

    const handleFileSelect = () => {
        fileInputRef.current?.click();
    };

    const uploadFile = async (file: File) => {
        const currentUploadId = ++uploadId.current;
        xhrRef.current?.abort?.();
        xhrRef.current = null;
        if (onUploadStart) {
            onUploadStart();
        }
        setFileName(file.name);
        setStatus('uploading');
        setProgress(0);
        setErrorMessage(null);

        try {
            const formData = new FormData();
            formData.append('file', file);

            const xhr = new XMLHttpRequest();
            xhrRef.current = xhr;

            xhr.upload.addEventListener('progress', event => {
                if (currentUploadId === uploadId.current && event.lengthComputable) {
                    const percentComplete = Math.round((event.loaded / event.total) * 100);
                    setProgress(percentComplete);
                }
            });

            await new Promise<ArtifactUploadResponse>((resolve, reject) => {
                const clearXhr = () => {
                    if (xhrRef.current === xhr) {
                        xhrRef.current = null;
                    }
                };
                xhr.onload = () => {
                    clearXhr();
                    if (currentUploadId !== uploadId.current) {
                        reject(new Error('Upload cancelled'));
                        return;
                    }
                    if (xhr.status >= 200 && xhr.status < 300) {
                        let response: ArtifactUploadResponse;
                        try {
                            response = JSON.parse(xhr.responseText) as ArtifactUploadResponse;
                        } catch {
                            reject(new Error('Failed to parse response'));
                            return;
                        }
                        Promise.resolve()
                            .then(() => onUploadComplete?.(response))
                            .then(() => {
                                if (currentUploadId === uploadId.current) {
                                    setStatus('success');
                                }
                                resolve(response);
                            })
                            .catch(error => {
                                reject(error instanceof Error ? error : new Error('Failed to complete upload'));
                            });
                    } else {
                        if (xhr.status === 401) {
                            redirectToLoginOnUnauthorized();
                        }
                        const statusText = xhr.statusText || `HTTP ${xhr.status}`;
                        reject(new Error(`Upload failed: ${statusText}`));
                    }
                };

                xhr.onerror = () => {
                    clearXhr();
                    reject(new Error('Network error'));
                };

                xhr.onabort = () => {
                    clearXhr();
                    reject(new Error('Upload cancelled'));
                };

                xhr.open('POST', uiUrl(`upload-artifacts/${encodeURIComponent(namespace)}/${encodeURIComponent(workflowTemplateName)}/${encodeURIComponent(artifactName)}`));
                xhr.send(formData);
            });
        } catch (error) {
            if (currentUploadId !== uploadId.current) {
                return;
            }
            setStatus('error');
            const errorMsg = error instanceof Error ? error.message : 'Unknown error';
            setErrorMessage(errorMsg);
            if (onError) {
                onError(error instanceof Error ? error : new Error(errorMsg));
            }
        }
    };

    const handleFileChange = (event: React.ChangeEvent<HTMLInputElement>) => {
        const file = event.target.files?.[0];
        event.target.value = '';
        if (!file) {
            return;
        }
        uploadFile(file);
    };

    const handleDragOver = (event: React.DragEvent<HTMLDivElement>) => {
        event.preventDefault();
        event.stopPropagation();
        setIsDragging(true);
    };

    const handleDragLeave = (event: React.DragEvent<HTMLDivElement>) => {
        event.preventDefault();
        event.stopPropagation();
        setIsDragging(false);
    };

    const handleDrop = (event: React.DragEvent<HTMLDivElement>) => {
        event.preventDefault();
        event.stopPropagation();
        setIsDragging(false);
        const file = event.dataTransfer.files?.[0];
        if (file) {
            uploadFile(file);
        }
    };

    const handleReset = () => {
        uploadId.current++;
        xhrRef.current?.abort?.();
        xhrRef.current = null;
        setStatus('idle');
        setProgress(0);
        setFileName(null);
        setErrorMessage(null);
        if (fileInputRef.current) {
            fileInputRef.current.value = '';
        }
    };

    return (
        <div className='artifacts-input'>
            <input ref={fileInputRef} type='file' onChange={handleFileChange} style={{display: 'none'}} />

            {status === 'idle' && (
                <div
                    className={`artifacts-input__dropzone${isDragging ? ' artifacts-input__dropzone--dragging' : ''}`}
                    onClick={handleFileSelect}
                    onDragOver={handleDragOver}
                    onDragLeave={handleDragLeave}
                    onDrop={handleDrop}>
                    <i className='fa fa-upload' />
                    <span>Click to select a file or drag and drop</span>
                </div>
            )}

            {status === 'uploading' && (
                <div className='artifacts-input__progress'>
                    <div className='artifacts-input__file-name'>
                        <i className='fa fa-file' /> {fileName}
                    </div>
                    <div className='artifacts-input__progress-bar'>
                        <div className='artifacts-input__progress-fill' style={{width: `${progress}%`}} />
                    </div>
                    <div className='artifacts-input__progress-text'>{progress}%</div>
                </div>
            )}

            {status === 'success' && (
                <div className='artifacts-input__success'>
                    <i className='fa fa-check-circle' />
                    <span>{fileName} uploaded successfully</span>
                    <button className='argo-button argo-button--base-o' onClick={handleReset}>
                        Upload Another
                    </button>
                </div>
            )}

            {status === 'error' && (
                <div className='artifacts-input__error'>
                    <i className='fa fa-exclamation-circle' />
                    <span>{errorMessage}</span>
                    <button className='argo-button argo-button--base-o' onClick={handleReset}>
                        Try Again
                    </button>
                </div>
            )}
        </div>
    );
}
