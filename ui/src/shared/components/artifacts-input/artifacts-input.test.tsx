import {act, fireEvent, render, screen} from '@testing-library/react';
import React from 'react';

import {ArtifactsInput, ArtifactUploadResponse} from './artifacts-input';

// Minimal XMLHttpRequest stub — captures open/send/onload/onerror so tests can
// simulate a completion (or a network error) at the moment they want to.
interface MockXHR {
    open: jest.Mock;
    send: jest.Mock;
    abort: jest.Mock;
    upload: {addEventListener: jest.Mock; listeners: Record<string, (event: ProgressEvent) => void>};
    onload: (() => void) | null;
    onerror: (() => void) | null;
    onabort: (() => void) | null;
    status: number;
    statusText: string;
    responseText: string;
}

function createMockXHR(): MockXHR {
    const listeners: Record<string, (event: ProgressEvent) => void> = {};
    return {
        open: jest.fn(),
        send: jest.fn(),
        abort: jest.fn(),
        upload: {
            addEventListener: jest.fn((event: string, cb: (event: ProgressEvent) => void) => {
                listeners[event] = cb;
            }),
            listeners
        },
        onload: null,
        onerror: null,
        onabort: null,
        status: 200,
        statusText: 'OK',
        responseText: ''
    };
}

function installMockXHR(): MockXHR {
    const xhr = createMockXHR();
    (window as unknown as {XMLHttpRequest: unknown}).XMLHttpRequest = jest.fn(() => xhr);
    return xhr;
}

function installMockXHRs(...xhrs: MockXHR[]) {
    let index = 0;
    (window as unknown as {XMLHttpRequest: unknown}).XMLHttpRequest = jest.fn(() => xhrs[Math.min(index++, xhrs.length - 1)]);
}

function makeFile(name = 'input.zip', contents = 'hello'): File {
    return new File([contents], name, {type: 'application/zip'});
}

async function flush() {
    // Let the queued promises inside uploadFile settle before assertions.
    await act(async () => {
        await Promise.resolve();
        await Promise.resolve();
        await Promise.resolve();
    });
}

describe('ArtifactsInput', () => {
    const defaultProps = {
        namespace: 'argo',
        workflowTemplateName: 'my-template',
        artifactName: 'input-artifact'
    };

    afterEach(() => {
        jest.restoreAllMocks();
    });

    it('POSTs to the upload endpoint with URL-encoded path parts and reports success', async () => {
        const xhr = installMockXHR();
        const onUploadComplete = jest.fn();
        const onUploadStart = jest.fn();

        render(<ArtifactsInput {...defaultProps} namespace='team/argo' onUploadStart={onUploadStart} onUploadComplete={onUploadComplete} />);

        const fileInput = document.querySelector('input[type="file"]') as HTMLInputElement;
        fireEvent.change(fileInput, {target: {files: [makeFile()]}});

        expect(onUploadStart).toHaveBeenCalledTimes(1);
        expect(xhr.open).toHaveBeenCalledWith(
            'POST',
            // 'team/argo' contains a '/' so the namespace path segment must be encoded.
            '/upload-artifacts/team%2Fargo/my-template/input-artifact'
        );
        expect(xhr.send).toHaveBeenCalledTimes(1);
        expect(fileInput.value).toBe('');

        // Simulate a successful upload response.
        xhr.status = 201;
        xhr.responseText = JSON.stringify({name: 'input-artifact', key: 'uploads/argo/abc/input.zip'});
        act(() => {
            xhr.onload?.();
        });
        await flush();

        expect(onUploadComplete).toHaveBeenCalledTimes(1);
        const response: ArtifactUploadResponse = onUploadComplete.mock.calls[0][0];
        expect(response.key).toBe('uploads/argo/abc/input.zip');
        expect(screen.getByText(/uploaded successfully/i)).toBeTruthy();
    });

    it('POSTs to the upload endpoint prefixed with the configured base href', async () => {
        const base = document.createElement('base');
        base.setAttribute('href', '/argo/');
        document.head.appendChild(base);

        const xhr = installMockXHR();
        render(<ArtifactsInput {...defaultProps} />);

        const fileInput = document.querySelector('input[type="file"]') as HTMLInputElement;
        fireEvent.change(fileInput, {target: {files: [makeFile()]}});

        expect(xhr.open).toHaveBeenCalledWith('POST', '/argo/upload-artifacts/argo/my-template/input-artifact');

        document.head.removeChild(base);
    });

    it('updates progress from upload progress events', async () => {
        const xhr = installMockXHR();
        render(<ArtifactsInput {...defaultProps} />);

        const fileInput = document.querySelector('input[type="file"]') as HTMLInputElement;
        fireEvent.change(fileInput, {target: {files: [makeFile()]}});

        act(() => {
            xhr.upload.listeners.progress?.({lengthComputable: true, loaded: 250, total: 1000} as ProgressEvent);
        });

        expect(screen.getByText('25%')).toBeTruthy();
    });

    it('surfaces a non-2xx response as an error', async () => {
        const xhr = installMockXHR();
        const onError = jest.fn();
        render(<ArtifactsInput {...defaultProps} onError={onError} />);

        const fileInput = document.querySelector('input[type="file"]') as HTMLInputElement;
        fireEvent.change(fileInput, {target: {files: [makeFile()]}});

        xhr.status = 413;
        xhr.statusText = 'Request Entity Too Large';
        act(() => {
            xhr.onload?.();
        });
        await flush();

        expect(onError).toHaveBeenCalledTimes(1);
        expect(onError.mock.calls[0][0].message).toMatch(/Request Entity Too Large/);
        expect(screen.getByText(/Request Entity Too Large/)).toBeTruthy();
    });

    it('includes the numeric status when statusText is empty', async () => {
        const xhr = installMockXHR();
        const onError = jest.fn();
        render(<ArtifactsInput {...defaultProps} onError={onError} />);
        fireEvent.change(document.querySelector('input[type="file"]') as HTMLInputElement, {target: {files: [makeFile()]}});
        xhr.status = 500;
        xhr.statusText = '';
        act(() => {
            xhr.onload?.();
        });
        await flush();
        expect(onError).toHaveBeenCalledTimes(1);
        expect(onError.mock.calls[0][0].message).toMatch(/500/);
    });

    it('handles 401 as an upload error', async () => {
        const xhr = installMockXHR();
        const onError = jest.fn();
        render(<ArtifactsInput {...defaultProps} onError={onError} />);
        fireEvent.change(document.querySelector('input[type="file"]') as HTMLInputElement, {target: {files: [makeFile()]}});
        xhr.status = 401;
        xhr.statusText = 'Unauthorized';
        act(() => {
            xhr.onload?.();
        });
        await flush();
        expect(onError).toHaveBeenCalledTimes(1);
        expect(onError.mock.calls[0][0].message).toMatch(/Unauthorized/);
        expect(screen.getByText(/Unauthorized/)).toBeTruthy();
    });

    it('surfaces JSON parse failure on a 2xx response as an error', async () => {
        const xhr = installMockXHR();
        const onError = jest.fn();
        const onUploadComplete = jest.fn();
        render(<ArtifactsInput {...defaultProps} onError={onError} onUploadComplete={onUploadComplete} />);

        const fileInput = document.querySelector('input[type="file"]') as HTMLInputElement;
        fireEvent.change(fileInput, {target: {files: [makeFile()]}});

        xhr.status = 200;
        xhr.responseText = 'not-json';
        act(() => {
            xhr.onload?.();
        });
        await flush();

        expect(onUploadComplete).not.toHaveBeenCalled();
        expect(onError).toHaveBeenCalledTimes(1);
        expect(onError.mock.calls[0][0].message).toBe('Failed to parse response');
    });

    it('catches errors thrown by onUploadComplete', async () => {
        const xhr = installMockXHR();
        const onError = jest.fn();
        const onUploadComplete = jest.fn(() => {
            throw new Error('callback failed');
        });
        render(<ArtifactsInput {...defaultProps} onError={onError} onUploadComplete={onUploadComplete} />);
        fireEvent.change(document.querySelector('input[type="file"]') as HTMLInputElement, {target: {files: [makeFile()]}});
        xhr.status = 200;
        xhr.responseText = JSON.stringify({name: 'input-artifact', key: 'key'});
        act(() => {
            xhr.onload?.();
        });
        await flush();
        expect(onError).toHaveBeenCalledTimes(1);
        expect(onError.mock.calls[0][0].message).toBe('callback failed');
        expect(screen.getByText('callback failed')).toBeTruthy();
    });

    it('surfaces a network error as an error', async () => {
        const xhr = installMockXHR();
        const onError = jest.fn();
        render(<ArtifactsInput {...defaultProps} onError={onError} />);

        const fileInput = document.querySelector('input[type="file"]') as HTMLInputElement;
        fireEvent.change(fileInput, {target: {files: [makeFile()]}});

        act(() => {
            xhr.onerror?.();
        });
        await flush();

        expect(onError).toHaveBeenCalledTimes(1);
        expect(onError.mock.calls[0][0].message).toBe('Network error');
    });

    it('uploads a file dropped onto the dropzone', () => {
        const xhr = installMockXHR();
        render(<ArtifactsInput {...defaultProps} />);

        const dropzone = document.querySelector('.artifacts-input__dropzone') as HTMLElement;
        expect(dropzone).toBeTruthy();

        fireEvent.drop(dropzone, {dataTransfer: {files: [makeFile('dropped.zip')]}});

        expect(xhr.open).toHaveBeenCalledTimes(1);
        expect(xhr.send).toHaveBeenCalledTimes(1);
    });

    it('aborts an in-flight upload on unmount and before another upload', () => {
        const first = createMockXHR();
        const second = createMockXHR();
        installMockXHRs(first, second);
        const {unmount} = render(<ArtifactsInput {...defaultProps} />);
        const fileInput = document.querySelector('input[type="file"]') as HTMLInputElement;
        fireEvent.change(fileInput, {target: {files: [makeFile('one.zip')]}});
        fireEvent.change(fileInput, {target: {files: [makeFile('two.zip')]}});
        expect(first.abort).toHaveBeenCalledTimes(1);
        expect(second.send).toHaveBeenCalledTimes(1);
        unmount();
        expect(second.abort).toHaveBeenCalledTimes(1);
    });
});
