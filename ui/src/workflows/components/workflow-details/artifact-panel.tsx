import * as React from 'react';
import {useEffect, useState} from 'react';

import {artifactKey, artifactURN} from '../../../shared/artifacts';
import {InspectorSection, MetadataCard} from '../../../shared/components/console-panel';
import ErrorBoundary from '../../../shared/components/error-boundary';
import {ErrorNotice} from '../../../shared/components/error-notice';
import {FirstTimeUserPanel} from '../../../shared/components/first-time-user-panel';
import {GiveFeedbackLink} from '../../../shared/components/give-feedback-link';
import {LinkButton} from '../../../shared/components/link-button';
import {SuspenseMonacoEditor} from '../../../shared/components/suspense-monaco-editor';
import {Artifact, ArtifactRepository, execSpec, Workflow} from '../../../shared/models';
import {services} from '../../../shared/services';
import requests from '../../../shared/services/requests';
import {useCollectEvent} from '../../../shared/use-collect-event';

export function ArtifactPanel({
    workflow,
    artifact,
    archived,
    artifactRepository
}: {
    workflow: Workflow;
    artifact: Artifact & {nodeId: string; artifactNameDiscriminator: string};
    archived: boolean;
    artifactRepository: ArtifactRepository;
}) {
    const input = artifact.artifactNameDiscriminator === 'input';
    const downloadUrl = services.workflows.getArtifactDownloadUrl(workflow, artifact.nodeId, artifact.name, archived, input);

    const urn = artifactURN(artifact, artifactRepository);
    const key = artifactKey(artifact);
    const isDir = key.endsWith('/');
    const filename = key.split('/').pop();
    const ext = filename.split('.').pop();

    const [show, setShow] = useState(false);
    const [error, setError] = useState<Error>();
    const [object, setObject] = useState<any>();

    const tgz = !input && !artifact.archive?.none; // the key can be wrong about the file type
    const supported = !tgz && (isDir || ['gif', 'jpg', 'jpeg', 'json', 'html', 'png', 'txt'].includes(ext));
    useEffect(() => setShow(supported), [downloadUrl, ext, supported]);

    useEffect(() => {
        let cancelled = false;
        setObject(null);
        setError(null);
        if (ext === 'json') {
            requests
                .get(services.workflows.artifactPath(workflow, artifact.nodeId, artifact.name, archived, input))
                .then(r => r.text)
                .then(text => {
                    if (!cancelled) setObject(text);
                })
                .catch(err => {
                    if (!cancelled) setError(err);
                });
        }
        return () => {
            cancelled = true;
        };
    }, [downloadUrl, ext]);
    useCollectEvent('openedArtifactPanel');

    const spec = workflow.status ? execSpec(workflow) : workflow.spec;
    const templateName = workflow.status?.nodes?.[artifact.nodeId]?.templateName;
    const artifacts = templateName ? spec?.templates?.find(t => t.name === templateName)?.outputs?.artifacts : undefined;
    let artifactGCStrategy = '';
    if (artifacts !== undefined) {
        artifactGCStrategy = artifacts.find(a => a.name === artifact.name)?.artifactGC?.strategy || spec?.artifactGC?.strategy || '';
    }

    return (
        <div className='workflow-node-info'>
            <header className='workflow-node-info__header'>
                <p className='ui-eyebrow'>{input ? 'Input artifact' : 'Output artifact'}</p>
                <div className='workflow-node-info__title-row'>
                    <h2 className='workflow-node-info__title'>{artifact.name}</h2>
                </div>
            </header>
            <FirstTimeUserPanel
                id='ArtifactPanel'
                explanation={
                    'This panel shows your workflow artifacts. This will work for any artifact that the argo-server can access. ' +
                    'That typically means you used access/key to connect to the repository, rather than annotations like eks.amazonaws.com/role-arn.'
                }>
                <ErrorBoundary>
                    <div className='inspector-stack'>
                        <InspectorSection
                            eyebrow='Metadata'
                            actions={
                                !artifact.deleted && (
                                    <LinkButton to={downloadUrl}>
                                        <i className='fa fa-download' aria-hidden='true' /> {filename || 'Download'}
                                    </LinkButton>
                                )
                            }>
                            <MetadataCard
                                rows={[
                                    {label: 'Name', value: artifact.name, copyValue: artifact.name, mono: true},
                                    {label: 'Location', value: urn, copyValue: urn, mono: true},
                                    ...(artifactGCStrategy && artifactGCStrategy !== 'Never' && !artifact.deleted
                                        ? [
                                              {
                                                  label: 'Garbage collection',
                                                  value: `Deleted after workflow ${artifactGCStrategy === 'OnWorkflowCompletion' ? 'completes' : 'is deleted'}`
                                              }
                                          ]
                                        : [])
                                ]}
                            />
                        </InspectorSection>
                        {error && <ErrorNotice error={error} />}
                        <InspectorSection eyebrow='Preview'>
                            {artifact.deleted ? (
                                <p className='inspector-empty-note'>Artifact has been deleted.</p>
                            ) : show ? (
                                <ViewBox>
                                    {object ? (
                                        <SuspenseMonacoEditor
                                            value={object}
                                            language='json'
                                            height='500px'
                                            options={{
                                                readOnly: true,
                                                minimap: {
                                                    enabled: false
                                                },
                                                guides: {
                                                    indentation: true
                                                }
                                            }}
                                        />
                                    ) : (
                                        <iframe title={`Artifact ${artifact.name}`} src={downloadUrl} style={{width: '100%', height: '500px', border: 'none'}} />
                                    )}
                                </ViewBox>
                            ) : tgz ? (
                                <p className='inspector-empty-note'>Artifact cannot be previewed because it is a compressed tar archive (.tgz).</p>
                            ) : (
                                <p className='inspector-empty-note'>
                                    Unknown extension &quot;{ext}&quot; —{' '}
                                    <button type='button' className='argo-button argo-button--base-o argo-button--sm' onClick={() => setShow(true)}>
                                        Preview anyway
                                    </button>
                                </p>
                            )}
                        </InspectorSection>
                        <GiveFeedbackLink href='https://github.com/argoproj/argo-workflows/issues/7743' />
                    </div>
                </ErrorBoundary>
            </FirstTimeUserPanel>
        </div>
    );
}

const ViewBox = ({children}: {children: React.ReactElement}) => (
    <div style={{border: '1px solid var(--border)', borderRadius: 'var(--radius-lg)', overflow: 'hidden', background: 'var(--surface)'}}>{children}</div>
);
