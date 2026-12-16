"""Fail-closed fixtures, with opt-in real Go preparation/cache behavior proofs."""
import argparse
import contextlib
import copy
import io
import json
import os
import re
import shlex
from pathlib import Path
import signal
import subprocess
import tempfile
import threading
import unittest
from unittest import mock

import runner


# Pinned from the original 105-root campaign (8fabe0ac), not from the live
# manifest. A renamed root or moved source must not silently replace coverage.
ORIGINAL_CONTROLLED_BASELINE = frozenset(
    (package, test, f'{package[2:]}/{source}_test.go')
    for package, sources in {
        './pkg/api': {
            'bot_blocked_publication_http': ('TestBotBlockedExplanationPublicationHTTP',),
            'bot_employee_presentation_http': ('TestEmployeePresentationHTTPAcceptance',),
            'bot_employee_skill_publication_http': ('TestBotReviewedSkillFailurePublicationHTTPReopen',),
            'bot_employee_title_http': ('TestEmployeePrivateChatHTTPAcceptance',),
            'bot_event_stream': ('TestBotEventsHTTPAcceptance',),
            'bot_generation_health_http': ('TestBotGenerationHealthHTTPQuick', 'TestBotGenerationHealthHTTPStops'),
            'bot_home_delivery_composed': ('TestBotHomeDeliveryComposedHTTPAcceptance',),
            'bot_mandate_restart_acceptance': ('TestBotAgentContinuityHTTPAcceptance',),
            'bot_mandate_runtime_acceptance': ('TestBotMandateRuntimeHTTPAcceptance',),
            'bot_notifications_acceptance': ('TestBotNotifications', 'TestBotAgentDeliveryHTTPAcceptance'),
            'bot_private_mcp_http': ('TestEmployeePrivateConfiguredMCPHTTP',),
            'bot_progress_clock_acceptance': ('TestBotProgressSixHourClockAcceptance',),
            'bot_progress_controls_http': ('TestBotProgressLifecycleHTTP', 'TestBotProgressRestartHTTP', 'TestBotProgressDeleteHTTP', 'TestBotProgressStateSSE'),
            'bot_progress_employee_http': ('TestBotProgressEmployeeHTTP',),
            'bot_progress_mandate_profile': ('TestBotProgressMandateTwelveReadProfile',),
            'bot_progress_recovery_http': ('TestBotProgressRecoveryHTTP',),
            'bot_progress_synthesis_receipt_http': ('TestBotProgressSynthesisReceiptHTTP',),
            'bot_runner_title_followup': ('TestBotTitleConfirmedLaterQuestionContinuation',),
            'bot_runtime_acceptance': ('TestBotEmployeeExplicitFileHTTP', 'TestBotRuntimeHTTPAcceptance', 'TestBotChatFirstConversationHTTPAcceptance'),
            'bot_scheduled_new_run_process_acceptance': ('TestBotDatabaseScheduledOccurrenceHTTP',),
            'bot_skill_recovery_acceptance': ('TestBotSkillRecoveryHTTPAcceptance',),
            'bot_skill_storage_acceptance': ('TestBotSkillStorageHTTPAcceptance',),
            'bot_synthesis_recovery_http': ('TestBotSynthesisRecoveryHTTP',),
            'bot_title_answer_authority': ('TestBotTitleAnswerAuthorityHTTPRegression',),
            'bot_title_mandate_narration_http': ('TestBotTitleMandateAcknowledgementHomeHTTP', 'TestBotEmployeeObjectiveInquiryHTTP'),
            'bot_title_schedule_followup_http': ('TestBotTitleSchedulingFollowupLatestInputHTTP',),
            'bot_title_state_acceptance': ('TestBotTitleConfirmationStateHTTPAcceptance', 'TestBotRunStateHTTPAcceptance'),
            'bot_skill_runtime_acceptance': ('TestBotAgentLearningHTTPAcceptance', 'TestBotAgentLearningRejectionHTTPAcceptance', 'TestBotAgentOptionalWorkSchemaHTTPAcceptance', 'TestBotSkillRuntimeHTTPAcceptance'),
            'bot_skill_eligibility_http': ('TestBotAgentLearningEligibilityHTTPAcceptance',),
            'bot_content_quality_http': ('TestBotContentQualityHTTPAcceptance',),
            'bot_work_runtime_acceptance': ('TestBotWorkPublicationHTTPAcceptance', 'TestBotWorkRuntimeHTTPAcceptance'),
            'bot_interactive_chat_acceptance': ('TestBotAgentProgressHTTPAcceptance', 'TestBotAgentCheckHTTPAcceptance', 'TestBotAgentSourceFallbackHTTPAcceptance', 'TestBotAgentWorkHTTPAcceptance', 'TestBotInteractiveChatHTTPAcceptance', 'TestBotInteractivePersonalHTTPAcceptance', 'TestBotInteractiveMissingRegistryHTTPAcceptance', 'TestBotInteractiveAuthorityHTTPAcceptance', 'TestBotInteractiveQuestionHTTPAcceptance'),
            'bot_progress_process_acceptance': ('TestBotProgressProcessRestartAcceptance',),
            'bot_budget_composed': ('TestBotBudgetComposedHTTP',),
            'bot_checkpoint_failure_composed': ('TestBotCheckpointFailureCommittedHTTP',),
            'bot_interactive_accounting_ledger': ('TestInteractiveAccountingDurableLedgerAndReplay',),
        },
        './pkg/daemon': {
            'bot_authorized_schedule_http': ('TestBotAuthorizedScheduleHTTPAcceptance', 'TestBotClarifiedScheduleHTTPAcceptance', 'TestEmployeeSynchronousScheduleHTTPAcceptance', 'TestEmployeeScheduleArtifactCrashRecoveryHTTP', 'TestEmployeeOriginalAuthorityExpiryContract', 'TestEmployeeScheduleArtifactChangedJobExpiryHTTP'),
            'bot_chat_configured_admission_parity': ('TestBotChatConfiguredAdmissionParityHTTP',),
            'bot_configured_browser_admission': ('TestBotConfiguredBrowserAdmissionHTTP',),
            'bot_configured_process_admission': ('TestBotConfiguredProcessAdmissionHTTP',),
            'bot_configured_protocol_admission': ('TestBotConfiguredProtocolAdmissionHTTP',),
            'bot_configured_search_resume': ('TestBotConfiguredSearchOwnerResumeHTTP',),
            'bot_configured_service_admission': ('TestBotConfiguredServiceAdmissionHTTP',),
            'bot_recovered_schedule_cleanup_http': ('TestBotRecoveredScheduleCleanupHTTP',),
            'bot_uncertain_effect_crash_http': ('TestBotUncertainEffectCrashHTTPNoReplay',),
            'bot_uncertain_effect_restart_http': ('TestBotUncertainEffectRestartHTTPNoReplay',),
            'bot_skill_schedule_http': ('TestBotAgentScheduleHTTPAcceptance',),
            'bot_skill_title_followup_http': ('TestBotSkillTitleFollowupHTTPAcceptance',),
            'bot_employee_operations_acceptance': ('TestBotEmployeeOperationsHTTPAcceptance',),
            'bot_execution_intent': ('TestBotIntentHTTPWorkerConversation',),
            'bot_filefirst_worker_http': ('TestBotFileFirstWorkerHTTP',),
            'bot_title_search_http': ('TestBotTitleConfiguredSearchHTTP',),
            'bot_prepared_plan_admission_http': ('TestBotOwnerPlanConsentHTTP', 'TestPrivateWorkerNormalModeHTTP', 'TestBotPreparedPlanAdmissionHTTP', 'TestPrivateWorkerPlanModeHTTP'),
            'bot_startup_order': ('TestDaemonBotStartupOrder',),
            'bot_correction_followup': ('TestBotCorrectionFollowupHTTPWorker',),
            'bot_configured_search_acceptance': ('TestBotConfiguredSearchHTTPAcceptance',),
            'bot_captured_drill_http': ('TestCapturedScheduledDrillDriftHTTP',),
            'bot_optional_skill_read_http': ('TestBotOptionalSkillReadNoApprovalHTTP',),
            'bot_private_fresh_approval_http': ('TestPrivateInteractiveFreshUnknownHTTPExactOnce',),
            'bot_chat_configured_continuous': ('TestBotChatConfiguredContinuousAdmissionParityHTTP',),
            'bot_trigger_execution': ('TestBotExternalTriggersHTTPWorkerExecution',),
            'bot_draft_approval_http': ('TestBotApproveContinueHTTPWorkerExactOnce', 'TestBotIntentHTTPWorkerDraftApprovalExactOnce'),
            'bot_home_setup': ('TestBotHomeSetupHTTPConfiguredDaemon',),
            'bot_progress_schedule_http': ('TestBotProgressScheduledAdmissionHTTP',),
        },
        './pkg/launcher': {
            'bot_employee_research_factory': ('TestBotEmployeeGuidedResearchProductionJourney',),
            'bot_configured_search_sap': ('TestBotConfiguredSearchSAPProductionParity',),
            'bot_routine_capture_runner': ('TestBotWorkResponsibilityContinuityRunner',),
            'bot_shared_runtime': ('TestBotSharedRuntimeFailedFetchAlternateCommittedAcceptance',),
            'bot_capability_fixture': ('TestBotSharedEmailSMTPExactApproval',),
            'bot_email_tools': ('TestBotEmailSMTPScopedSend',),
            'bot_email_reply': ('TestBotEmailReplySMTPSnapshot',),
            'bot_proposal_http': ('TestBotConversationalControlHTTPAcceptance',),
        },
        './pkg/store/entstore': {
            'bot_approval_chat': ('TestBotApprovalSQLiteReopenChatRunner',),
            'bot_interaction_chat': ('TestBotQuestionSQLiteReopenChatRunner', 'TestBotApproveContinueQuestionHTTP'),
        },
    }.items()
    for source, tests in sources.items()
    for test in tests
)

# Register additions explicitly; never grow the campaign by reading the manifest
# into this set. Later composed roots belong here, not in the pinned baseline.
CONTROLLED_EXTENSIONS = frozenset({
    ('./pkg/launcher', 'TestCodePlanNoAssistantPrefillRunTurnAcceptance', 'pkg/launcher/code_plan_prefill_test.go'),
    ('./pkg/store/entstore', 'TestBotExecutorAdmissionBootstrap', 'pkg/store/entstore/bot_executor_test.go'),
    ('./pkg/store/entstore', 'TestComputeOwnershipHTTPAcceptance', 'pkg/store/entstore/bot_executor_test.go'),
    ('./pkg/launcher', 'TestBotComputeDurableManagerSQLiteAdmission', 'pkg/launcher/bot_home_manager_test.go'),
    ('./pkg/launcher', 'TestStudioChatRuntimeFactoryManagedTurnLifecycle', 'pkg/launcher/chat_construction_test.go'),
    ('./pkg/launcher', 'TestChatComputeTurnModeAndFinalLifecycle', 'pkg/launcher/chat_construction_test.go'),
    ('./pkg/api', 'TestSessionFileStorageHTTPAcceptance', 'pkg/api/session_file_storage_test.go'),
    ('./pkg/api', 'TestResumedUnboundChatAdoptsSharedStorageHTTPAcceptance', 'pkg/api/session_file_storage_test.go'),
    ('./pkg/api', 'TestSharedSessionFilesServiceContract', 'pkg/api/session_file_storage_test.go'),
    ('./pkg/sandbox', 'TestFileServiceHTTPAcceptance', 'pkg/sandbox/file_service_test.go'),
    ('./pkg/daemon', 'TestBotRetentionK8sReleasedComputeRetirement', 'pkg/daemon/bot_retention_k8s_test.go'),
    ('./pkg/api', 'TestEmployeeWorkerPanicContainedSubprocess', 'pkg/api/bot_employee_worker_join_regression_test.go'),
    ('./pkg/api', 'TestEmployeeWorkerContinueAfterSteerRetainsActualDispatch', 'pkg/api/bot_employee_worker_join_regression_test.go'),
    ('./pkg/launcher', 'TestEmployeeWorkerBuiltinOutputRegistration', 'pkg/launcher/bot_generated_artifacts_worker_regression_test.go'),
    ('./pkg/launcher', 'TestBotProgressAnthropicSharedSettlementHTTP', 'pkg/launcher/bot_progress_billing_http_test.go'),
    ('./pkg/provider', 'TestAccountingLLMAnthropicHTTPUsage', 'pkg/provider/accounting_provenance_test.go'),
    ('./pkg/launcher', 'TestBotFinalOutcomeWireOneEvent', 'pkg/launcher/tui_bots_wire_test.go'),
    ('./pkg/launcher', 'TestBotProgressCopiedWorkerParentBeforeModelAfterBoundedAwait', 'pkg/launcher/bot_progress_worker_local_regression_test.go'),
    ('./pkg/launcher', 'TestBotProtectedBrowserWaitHeadedReceipt', 'pkg/launcher/bot_browser_wait_protected_test.go'),
    ('./pkg/tools', 'TestProtectedBrowserWaitHeadedAcceptance', 'pkg/tools/browser_wait_protected_test.go'),
    ('./pkg/api', 'TestEmployeeFailedReadWorkerThenSuccessfulWorker', 'pkg/api/bot_employee_discardable_worker_test.go'),
    ('./pkg/daemon', 'TestEmployeeInspectedNoChangeFollowupDocker', 'pkg/daemon/bot_employee_dialog_no_budget_docker_test.go'),
    ('./pkg/launcher', 'TestEmployeeSavedRasterNoBudgetHTTP', 'pkg/launcher/bot_no_budget_http_test.go'),
    ('./pkg/daemon', 'TestEmployeeDialogCorrectionNoBudgetDocker', 'pkg/daemon/bot_employee_dialog_no_budget_docker_test.go'),
    ('./pkg/api', 'TestBotConcreteBlockerWorkerHTTP', 'pkg/api/bot_concrete_blocker_http_test.go'),
    ('./pkg/api', 'TestBotConcreteBlockerBrowserAcceptance', 'pkg/api/bot_concrete_blocker_browser_test.go'),
    ('./pkg/store/entstore', 'TestBotBlockerFinalPublicationAtomicCommit', 'pkg/store/entstore/bot_blocker_publication_test.go'),
    ('./pkg/launcher', 'TestEmployeeSavedRasterSAPBudgetFinalHTTP', 'pkg/launcher/bot_model_estimation_http_test.go'),
    ('./pkg/daemon', 'TestEmployeeLegacySendWaitScreenshotDocker', 'pkg/daemon/bot_employee_legacy_screenshot_docker_test.go'),
    ('./pkg/daemon', 'TestBotModelSubmissionMetadataLatency', 'pkg/daemon/bot_model_submission_latency_test.go'),
    ('./pkg/daemon', 'TestProductionBotMandateSingleMetadataDiscovery', 'pkg/daemon/bot_mandate_single_discovery_test.go'),
    ('./pkg/daemon', 'TestEmployeeTitleHomePrerequisiteFailureDocker', 'pkg/daemon/bot_home_prerequisite_docker_test.go'),
    ('./pkg/daemon', 'TestEmployeeTitleResumeWorkerStartupDocker', 'pkg/daemon/bot_worker_startup_conflict_docker_test.go'),
    ('./pkg/daemon', 'TestBotHomeResumePreparationDocker', 'pkg/daemon/bot_home_resume_docker_test.go'),
    ('./pkg/daemon', 'TestEmployeeOwnershipDockerAcceptance', 'pkg/daemon/bot_employee_ownership_docker_test.go'),
    ('./pkg/api', 'TestBotFinalOutcomeBrowserAcceptance', 'pkg/api/bot_final_outcome_browser_test.go'),
    ('./pkg/api', 'TestEmployeeSavedArtifactFollowupHTTP', 'pkg/api/bot_employee_artifact_followup_http_test.go'),
    ('./pkg/api', 'TestEmployeeWorkerStopFencingPersistenceFailure', 'pkg/api/bot_employee_worker_stop_persistence_test.go'),
    ('./pkg/api', 'TestEmployeeWorkerTranscriptPanicContainedSubprocess', 'pkg/api/bot_employee_worker_stop_persistence_test.go'),
    ('./pkg/api', 'TestEmployeeArtifactCorrectionHTTPAcceptance', 'pkg/api/bot_employee_artifact_correction_http_test.go'),
    ('./pkg/api', 'TestEmployeeConstructionHTTPAcceptance', 'pkg/api/bot_employee_efficiency_test.go'),
    ('./pkg/store/entstore', 'TestMandateWorkerTwoApprovalQuotaContinuation', 'pkg/store/entstore/bot_worker_approval_quota_regression_test.go'),
    ('./pkg/api', 'TestEmployeeWorkerControlHTTPAcceptance', 'pkg/api/bot_employee_worker_control_http_test.go'),
    ('./pkg/api', 'TestEmployeeEfficiencyHTTPAcceptance', 'pkg/api/bot_employee_efficiency_test.go'),
    ('./pkg/api', 'TestBotFileWorkspaceBrowserAcceptance', 'pkg/api/bot_file_workspace_browser_test.go'),
    ('./pkg/daemon', 'TestBotChatNavigateScreenshotDockerAcceptance', 'pkg/daemon/bot_chat_tools_acceptance_test.go'),
    ('./pkg/daemon', 'TestBotKnowledgeRotationHTTPAcceptance', 'pkg/daemon/bot_knowledge_input_http_test.go'),
    ('./pkg/store/entstore', 'TestBotKnowledgeRetentionBackupRestore', 'pkg/store/entstore/backup_bot_knowledge_extraction_test.go'),
    ('./pkg/store/entstore', 'TestBotKnowledgeRetentionBackupRejectsMalformedPlan', 'pkg/store/entstore/backup_bot_knowledge_extraction_test.go'),
    ('./pkg/store/entstore', 'TestBotKnowledgeRotationDecisionReferences', 'pkg/store/entstore/bot_knowledge_extraction_test.go'),
    ('./pkg/launcher', 'TestCodePlanReviewIntentRunTurnAcceptance', 'pkg/launcher/code_plan_execution_test.go'),
    ('./pkg/daemon', 'TestBotSelectedHomeRecoveryHTTP', 'pkg/daemon/bot_filefirst_worker_http_test.go'),
    ('./pkg/daemon', 'TestBotSharedResourcesResetHTTP', 'pkg/daemon/bot_shared_resources_test.go'),
    ('./pkg/daemon', 'TestBotExecutorIdentityHTTP', 'pkg/daemon/bot_worker_candidates_test.go'),
    ('./pkg/daemon', 'TestBotKnowledgeEvidenceConflictHTTP', 'pkg/daemon/bot_knowledge_input_http_test.go'),
    ('./pkg/daemon', 'TestBotKnowledgeRefreshedCredentialHeldHTTP', 'pkg/daemon/bot_knowledge_input_http_test.go'),
    ('./pkg/daemon', 'TestBotKnowledgeRecallReopenedChatWithoutMemorySave', 'pkg/daemon/bot_knowledge_pending_test.go'),
    ('./pkg/daemon', 'TestBotCostDeliveryDurabilityHTTP', 'pkg/daemon/bot_worker_meter_resume_test.go'),
    ('./pkg/daemon', 'TestBotWorkerMaintainTerminalExecutorAfterRestart', 'pkg/daemon/bot_worker_candidates_test.go'),
    ('./pkg/daemon', 'TestBotCausalCorrectionHTTP', 'pkg/daemon/bot_knowledge_input_http_test.go'),
    ('./pkg/daemon', 'TestBotAffectedFileCorrectionHTTP', 'pkg/daemon/bot_knowledge_input_http_test.go'),
    ('./pkg/daemon', 'TestBotKnowledgePagedRecallReopenedChat', 'pkg/daemon/bot_knowledge_pending_test.go'),
    ('./pkg/daemon', 'TestBotLearningRefillDeletedCursorStartedWorker', 'pkg/daemon/bot_learning_worker_test.go'),
    ('./pkg/daemon', 'TestBotLazyModelOnlySequentialDockerAcceptance', 'pkg/daemon/bot_all_mode_docker_acceptance_test.go'),
    ('./pkg/daemon', 'TestBotTerminalMaintenanceDockerAcceptance', 'pkg/daemon/bot_delete_attached_docker_test.go'),
    ('./pkg/daemon', 'TestBotRestoreQuiescedDockerAcceptance', 'pkg/daemon/bot_delete_attached_docker_test.go'),
    ('./pkg/daemon', 'TestBotPermanentDeleteAttachedDockerAcceptance', 'pkg/daemon/bot_delete_attached_docker_test.go'),
    ('./pkg/daemon', 'TestBotPostTeardownKnowledgeDockerAcceptance', 'pkg/daemon/bot_knowledge_docker_test.go'),
    ('./pkg/store/entstore', 'TestBotMemoryRewriteRollbackReclamationAcceptance', 'pkg/store/entstore/bot_content_gc_test.go'),
    ('./pkg/store/entstore', 'TestBotMemorySelectedHomeReclamationAcceptance', 'pkg/store/entstore/bot_content_gc_test.go'),
    ('./pkg/daemon', 'TestBotKnowledgeRotationQuotaDoesNotBlockLaterCorrection', 'pkg/daemon/bot_knowledge_input_http_test.go'),
    ('./pkg/store/entstore', 'TestBotKnowledgeRotationPublicationCAS', 'pkg/store/entstore/bot_knowledge_extraction_test.go'),
    ('./pkg/store/entstore', 'TestBotKnowledgeRotationPhysicalCommitSQLRollback', 'pkg/store/entstore/bot_knowledge_extraction_test.go'),
    ('./pkg/store/entstore', 'TestBotKnowledgeRotationQuotaDoesNotBlockLaterCorrection', 'pkg/store/entstore/bot_knowledge_extraction_test.go'),
    ('./pkg/store/entstore', 'TestBotKnowledgeRotationFreshAuthority', 'pkg/store/entstore/bot_knowledge_extraction_test.go'),
    ('./pkg/sandbox/docker', 'TestBotKnowledgeRotationDockerPhysical', 'pkg/sandbox/docker/bot_knowledge_workspace_test.go'),
    ('./pkg/api', 'TestSessionBrowserDocker', 'pkg/api/session_browser_docker_test.go'),
    ('./pkg/sandbox/docker', 'TestDockerSessionPortRelayManaged', 'pkg/sandbox/docker/session_port_docker_test.go'),
    ('./pkg/sandbox/docker', 'TestDockerSessionServiceLifecycle', 'pkg/sandbox/docker/session_port_docker_test.go'),
    ('./pkg/sandbox/docker', 'TestDockerSessionBrowserAcrossTurns', 'pkg/sandbox/docker/session_port_docker_test.go'),
})


def assert_controlled_manifest(entries):
    """Validate exact campaign identity before deriving any acceptance count."""
    check = unittest.TestCase()
    check.assertEqual(len(ORIGINAL_CONTROLLED_BASELINE), 105)
    counts = {}
    for package, _, _ in ORIGINAL_CONTROLLED_BASELINE:
        counts[package] = counts.get(package, 0) + 1
    check.assertEqual(counts, {'./pkg/api': 57, './pkg/daemon': 37,
                              './pkg/launcher': 8, './pkg/store/entstore': 3})
    check.assertFalse(ORIGINAL_CONTROLLED_BASELINE & CONTROLLED_EXTENSIONS)
    expected = ORIGINAL_CONTROLLED_BASELINE | CONTROLLED_EXTENSIONS
    actual = {(e['package'], e['test'], e['source']) for e in entries}
    check.assertEqual(len(entries), len(actual), 'duplicate controlled entry')
    check.assertEqual(actual, expected)
    return len(expected)


# These are real ordinary-discovery roots, not placeholder fixture names. None
# requires external infrastructure; their passing terminal events prove execution.
FAST_SENTINELS = {
    './pkg/api': (
        'TestBotConversationalControlHTTPAcceptance',
        'TestScopedChatRuntimeParserWrapper',
        'TestIsolatedBotWorkflowEvidence',
        'TestInternalIsolatedBotWorkflowEvidence',
        'TestSSODeviceSecurityHTTP',
        'TestSSODeviceSQLConsumeDeleteFailure',
        'TestSSODeviceExpiredAndLegacy',
        'TestSSODeviceSuccessHTTP',
    ),
    './pkg/daemon': (
        'TestBotConfiguredProtocolPolicyBoundaries',
        'TestIsolatedBotWorkflowEvidence',
        'TestBotIntentLiveGuardNeverElevatesConversation',
        'TestSubmissionRequiredReadAttribution',
    ),
    './pkg/store/entstore': (
        'TestBotContentVersionCodec',
        'TestBotContentVersionCodecMissingStorage',
        'TestDeviceSessionStoreMultiReplicaClaimCompleteAndConsume',
    ),
    './pkg/browser': ('TestNavigationGuardAllowLoopbackRetainsSSRFProtection',),
}


def assert_fast_report(report, entries, coverage):
    """Validate a real, full fast-tier report without running Go test bodies."""
    check = unittest.TestCase()
    check.assertEqual(report['schema_version'], 1)
    check.assertEqual(report['tier'], 'fast')
    check.assertIs(report['success'], True)
    check.assertIs(report['list_only'], False)
    check.assertEqual(report['errors'], [])
    assert_controlled_manifest(entries)
    discovered = report['discovered_packages']
    expected = runner.build_selection(discovered, entries, 'fast', count=report['count'])
    check.assertEqual(report['selected_roots'], expected['selected_roots'])
    check.assertEqual(report['excluded_roots'], expected['excluded_roots'])
    check.assertEqual(set(report['packages']), set(report['selected_roots']))
    for p, result in report['packages'].items():
        # Coverage can report pass for packages without test files; ordinary
        # discovery must confirm that identity before either status is accepted.
        if discovered[p]['has_test_files']:
            check.assertEqual(result['status'], 'pass', p)
        else:
            check.assertIn(result['status'], ('pass', 'skip'), p)
    for command in report['commands']:
        check.assertEqual(command['exit_code'], 0)
        check.assertEqual(command['errors'], [])
    controlled = {(e['package'], e['test']) for e in entries}
    passed = {}
    for observed in report['observed_tests']:
        p, name = observed['package'], observed['test']
        root = name.split('/', 1)[0]
        check.assertNotIn((p, root), controlled, f'controlled root/descendant executed: {p}:{name}')
        check.assertIn(root, report['selected_roots'][p])
        check.assertNotEqual(observed['status'], 'fail', f'{p}:{name}')
        if name == root and observed['status'] == 'pass':
            passed[(p, root)] = passed.get((p, root), 0) + 1
    for p, names in FAST_SENTINELS.items():
        for name in names:
            check.assertIn(name, discovered[p]['tests'], f'undiscovered sentinel: {p}:{name}')
            check.assertEqual(passed.get((p, name), 0), report['count'], f'fast sentinel did not pass: {p}:{name}')
    coverage = Path(coverage).resolve()
    check.assertEqual(report['coverage_path'], str(coverage))
    # Reuse the strict atomic profile parser, without overwriting the evidence.
    with tempfile.TemporaryDirectory() as tmp:
        runner.merge_coverage([(coverage, False)], Path(tmp) / 'validated.cover')
    lines = coverage.read_text().splitlines()
    check.assertGreater(len(lines), 1, 'coverage contains no statement blocks')
    check.assertTrue(any(int(line.rsplit(' ', 1)[1]) > 0 for line in lines[1:]),
                     'coverage contains no executed statements')


def assert_timing_report(report):
    """Validate wall-clock stages and real command evidence, never summed test CPU time."""
    check = unittest.TestCase()
    def number(value):
        check.assertIn(type(value), (int, float))
        check.assertTrue(runner.math.isfinite(value))
        check.assertGreaterEqual(value, 0)
        return value
    stages = report['timings']
    keys = ('go_list_seconds', 'test_list_seconds', 'discovery_seconds', 'selection_seconds',
            'execution_seconds', 'coverage_merge_seconds', 'total_seconds')
    for key in keys:
        number(stages[key])
    epsilon = 1e-6
    check.assertGreaterEqual(stages['discovery_seconds'] + epsilon,
                             stages['go_list_seconds'] + stages['test_list_seconds'])
    check.assertGreaterEqual(stages['total_seconds'] + epsilon,
                             sum(stages[k] for k in ('discovery_seconds', 'selection_seconds',
                                                     'execution_seconds', 'coverage_merge_seconds')))
    wall = number(report['wall_seconds'])
    check.assertGreaterEqual(wall + epsilon, stages['execution_seconds'] + stages['coverage_merge_seconds'])
    check.assertGreaterEqual(stages['total_seconds'] + epsilon, wall)
    if report.get('list_only'):
        check.assertEqual(stages['execution_seconds'], 0)
        check.assertEqual(stages['coverage_merge_seconds'], 0)
        return
    ranks = [c['submission_rank'] for c in report['commands']]
    check.assertEqual(sorted(ranks), list(range(len(ranks))))
    check.assertTrue(report['commands'], 'no command completion evidence')
    intervals = []
    for command in report['commands']:
        timing = command['timings']
        submitted = number(command['submitted_offset_seconds'])
        ended = number(timing['end_offset_seconds'])
        queue = number(timing['queue_seconds'])
        check.assertGreaterEqual(ended + epsilon, submitted)
        check.assertLessEqual(ended, stages['execution_seconds'] + epsilon)
        check.assertIn('exit_code', command)
        check.assertIsInstance(command['errors'], list)
        started = timing['start_offset_seconds']
        if started is None:
            check.assertIsNone(timing['elapsed_seconds'])
            check.assertIsNone(timing['first_package_start_offset_seconds'])
            check.assertIsNone(timing['preparation_seconds'])
            check.assertIsNone(command['exit_code'])
            check.assertTrue(command['errors'], 'unstarted command cannot claim success')
            check.assertAlmostEqual(queue, ended - submitted, delta=epsilon)
            continue
        number(started)
        check.assertGreaterEqual(started + epsilon, submitted)
        check.assertGreaterEqual(ended + epsilon, started)
        check.assertAlmostEqual(queue, started - submitted, delta=epsilon)
        check.assertAlmostEqual(number(timing['elapsed_seconds']), ended - started, delta=epsilon)
        check.assertIs(type(command['exit_code']), int)
        first = timing['first_package_start_offset_seconds']
        if first is None:
            check.assertIsNone(timing['preparation_seconds'])
        else:
            number(first)
            check.assertGreaterEqual(first + epsilon, started)
            check.assertLessEqual(first, ended + epsilon)
            check.assertAlmostEqual(number(timing['preparation_seconds']), first - started, delta=epsilon)
        if command['exit_code'] == 0 and not command['errors']:
            for p in command['packages']:
                check.assertIn(report['packages'][p]['status'], ('pass', 'skip'))
        if ended > started:
            intervals.extend([(started, 1), (ended, -1)])
    active = 0
    for _, change in sorted(intervals):
        active += change
        check.assertLessEqual(active, 2, 'more than two overlapping command intervals')
    check.assertEqual(active, 0)


def assert_controlled_listing(report, entries):
    """Prove every registered excluded root remains selectable after discovery."""
    check = unittest.TestCase()
    campaign_count = assert_controlled_manifest(entries)
    check.assertEqual(report['tier'], 'controlled')
    check.assertIs(report['success'], True)
    check.assertIs(report['list_only'], True)
    check.assertEqual(report['errors'], [])
    expected = runner.build_selection(report['discovered_packages'], entries, 'controlled')
    check.assertEqual(report['selected_roots'], expected['selected_roots'])
    check.assertEqual(sum(map(len, report['selected_roots'].values())), campaign_count)
    check.assertEqual(report['observed_tests'], [])


def entry(package='./pkg/a', name='TestControlled'):
    return {'package': package, 'test': name, 'source': package[2:] + '/journey_test.go',
            'rationale': 'Composed controlled runtime journey.'}


def package(name, tests=(), files=True):
    return {'import_path': 'example.test/repo/' + name[2:], 'tests': list(tests), 'has_test_files': files}


def event(identity, action, name=None, **extra):
    value = {'Package': identity, 'Action': action}
    if name is not None:
        value['Test'] = name
    value.update(extra)
    return json.dumps(value) + '\n'


class FakeProcess:
    def __init__(self, output, code=0):
        self.stdout = io.StringIO(output)
        self.code = code
        self.returncode = None
        self.pid = 87654321
        self.terminated = False

    def wait(self, timeout=None):
        self.returncode = self.code
        return self.code

    def poll(self):
        return self.returncode

    def terminate(self):
        self.terminated = True
        self.code = -15
        self.returncode = -15

    def kill(self):
        self.terminate()


class TierSelectorTests(unittest.TestCase):
    def setUp(self):
        self.entries = [entry()]
        self.packages = {'./pkg/a': package('./pkg/a', ['TestControlled', 'TestGuard']),
                         './pkg/b': package('./pkg/b', ['TestCodec', 'TestControlled']),
                         './pkg/empty': package('./pkg/empty', [], False)}

    def selection(self, tier='fast', **kwargs):
        return runner.build_selection(self.packages, self.entries, tier, **kwargs)

    def test_archive_roots_remain_pr_selected_not_reclassified(self):
        entries = runner.load_manifest()
        p = './pkg/store/entstore'
        names = ['TestBotFileInventoryScopedSQL', 'TestBotFileInventoryAllEnvelopeCategories']
        registered = {(e['package'], e['test']) for e in entries}
        for name in names:
            self.assertNotIn((p, name), registered)
        packages = {}
        for e in entries:
            packages.setdefault(e['package'], package(e['package']))['tests'].append(e['test'])
        packages.setdefault(p, package(p))['tests'].extend(names)
        fast = runner.build_selection(packages, entries, 'fast', package=p,
                                      run='^(' + '|'.join(names) + ')$')
        self.assertEqual(fast['selected_roots'], {p: sorted(names)})
        for name in names:
            self.assertNotIn(name, fast['excluded_roots'].get(p, []))
            for command in fast['commands']:
                argv = command['argv']
                if '-skip' in argv:
                    self.assertNotRegex(name, argv[argv.index('-skip') + 1])

    def test_selection_fixture_roots_remain_pr_selected_not_reclassified(self):
        entries = runner.load_manifest()
        p = './pkg/store/entstore'
        names = ['TestBotHomeRecoveryLegacyExistingOnly', 'TestBotHomePersonalTeamSwitchSavedScope',
                 'TestBotHomeRecoveryMalformedSelection', 'TestBotHomeRestoredGenerationExactRecovery',
                 'TestBotContentHomeConfigurationSQL', 'TestBotContentHomeConfigurationRollback']
        registered = {(e['package'], e['test']) for e in entries}
        for name in names:
            self.assertNotIn((p, name), registered)
        packages = {}
        for e in entries:
            packages.setdefault(e['package'], package(e['package']))['tests'].append(e['test'])
        packages.setdefault(p, package(p))['tests'].extend(names)
        fast = runner.build_selection(packages, entries, 'fast', package=p,
                                      run='^(' + '|'.join(names) + ')$')
        self.assertEqual(fast['selected_roots'], {p: sorted(names)})
        for name in names:
            self.assertNotIn(name, fast['excluded_roots'].get(p, []))
            for command in fast['commands']:
                argv = command['argv']
                if '-skip' in argv:
                    self.assertNotRegex(name, argv[argv.index('-skip') + 1])

    def test_fast_and_controlled_partition(self):
        fast, controlled = self.selection(), self.selection('controlled')
        for p, info in self.packages.items():
            f = set(fast['selected_roots'].get(p, []))
            c = set(controlled['selected_roots'].get(p, []))
            self.assertFalse(f & c)
            self.assertEqual(f | c, set(info['tests']))
        self.assertEqual(len(fast['commands']), 2)
        self.assertNotIn('-skip', fast['commands'][1]['argv'])
        self.assertIn('-skip', fast['commands'][0]['argv'])

    def test_package_qualified_name_collision(self):
        fast = self.selection()
        self.assertNotIn('TestControlled', fast['selected_roots']['./pkg/a'])
        self.assertIn('TestControlled', fast['selected_roots']['./pkg/b'])
        self.assertEqual(self.selection('controlled')['selected_roots'], {'./pkg/a': ['TestControlled']})

    def test_no_budget_docker_root_is_excluded_and_controlled_selectable(self):
        entries = runner.load_manifest()
        p = './pkg/daemon'
        name = 'TestEmployeeDialogCorrectionNoBudgetDocker'
        source = 'pkg/daemon/bot_employee_dialog_no_budget_docker_test.go'
        self.assertIn((p, name, source), CONTROLLED_EXTENSIONS)
        # Discover this root independently of the manifest, so a missing entry
        # cannot silently remove it from both sides of the fixture partition.
        packages = {p: package(p, ['TestBotWorkerWiredRuntimeDurableEventsAndOwnerPin', name])}
        for e in entries:
            info = packages.setdefault(e['package'], package(e['package']))
            if e['test'] not in info['tests']:
                info['tests'].append(e['test'])
        fast = runner.build_selection(packages, entries, 'fast', package=p)
        self.assertNotIn(name, fast['selected_roots'][p])
        self.assertIn(name, fast['excluded_roots'][p])
        argv = fast['commands'][0]['argv']
        self.assertRegex(name, argv[argv.index('-skip') + 1])
        controlled = runner.build_selection(packages, entries, 'controlled', package=p, run='^' + name + '$')
        self.assertEqual(controlled['selected_roots'], {p: [name]})

    def test_unified_composed_roots_are_controlled_and_guards_stay_fast(self):
        entries = runner.load_manifest()
        roots = {
            './pkg/store/entstore': ['TestBotExecutorAdmissionBootstrap', 'TestComputeOwnershipHTTPAcceptance'],
            './pkg/launcher': ['TestBotComputeDurableManagerSQLiteAdmission', 'TestStudioChatRuntimeFactoryManagedTurnLifecycle', 'TestChatComputeTurnModeAndFinalLifecycle'],
            './pkg/api': ['TestSessionFileStorageHTTPAcceptance', 'TestResumedUnboundChatAdoptsSharedStorageHTTPAcceptance', 'TestSharedSessionFilesServiceContract'],
            './pkg/sandbox': ['TestFileServiceHTTPAcceptance'],
        }
        guards = {
            './pkg/api': ['TestSessionFilesFreshAdmissionBeforeRuntime'],
            './pkg/sandbox': ['TestComputeRunTokenValidation', 'TestFileServiceFrameBound', 'TestFileServiceEnvelopeBounds', 'TestFileServicePrivateNamespace'],
        }
        packages = {}
        for e in entries:
            packages.setdefault(e['package'], package(e['package']))['tests'].append(e['test'])
        for p, names in roots.items():
            for name in names:
                self.assertIn(name, packages[p]['tests'], 'composed root missing registration')
        for p, names in guards.items():
            packages.setdefault(p, package(p))['tests'].extend(names)
        fast = runner.build_selection(packages, entries, 'fast')
        for p, names in guards.items():
            self.assertTrue(set(names) <= set(fast['selected_roots'][p]))
        for p, names in roots.items():
            self.assertTrue(set(names) <= set(fast['excluded_roots'][p]))
            for name in names:
                controlled = runner.build_selection(packages, entries, 'controlled', package=p, run='^' + name + '$')
                self.assertEqual(controlled['selected_roots'], {p: [name]})

    def test_unified_live_gate_defaults_and_drill_fail_closed_contract(self):
        makefile = (runner.ROOT / 'Makefile').read_text()
        self.assertIn('UNIFIED_FILES_BACKEND ?= all', makefile)
        for stage in ('unified-files', 'compute-lifecycle'):
            self.assertIn('--stage ' + stage + ' --backend $(UNIFIED_FILES_BACKEND)', makefile)
        drill = (runner.ROOT / 'tests/scenarios/unified-files-live.yaml').read_text()
        self.assertIn('type: drill_suite', drill)
        self.assertIn('type: drill\nsuite: unified-files-live', drill)
        for node in ('baseline', 'refresh_and_preview', 'restored_preview', 'exact_download', 'no_startup'):
            self.assertIn('name: ' + node, drill)
        self.assertIn('on_fail: stop', drill)
        self.assertIn('max_retries: 0', drill)
        self.assertIn('b["service_id"] == a["service_id"]', drill)
        self.assertIn('b["compute_creates"] == 0 and b["helper_creates"] == 0', drill)
        self.assertIn("digest !== '{{UNIFIED_FILES_SHA256}}'", drill)
        self.assertNotIn('tool: start_services', drill)

    def test_pinned_manifest_and_fast_sentinels(self):
        entries = runner.load_manifest()
        campaign_count = assert_controlled_manifest(entries)
        packages = {}
        for e in entries:
            packages.setdefault(e['package'], package(e['package']))['tests'].append(e['test'])
            self.assertTrue((runner.ROOT / e['source']).is_file())
        sentinels = FAST_SENTINELS
        for p, names in sentinels.items():
            packages.setdefault(p, package(p))['tests'].extend(names)
        fast = runner.build_selection(packages, entries, 'fast')
        for p, names in sentinels.items():
            self.assertTrue(set(names) <= set(fast['selected_roots'][p]))
        self.assertNotIn('TestBotConversationalControlHTTPAcceptance', fast['selected_roots']['./pkg/launcher'])
        self.assertEqual(sum(map(len, runner.build_selection(packages, entries, 'controlled')['selected_roots'].values())), campaign_count)

    def test_pinned_manifest_rejects_missing_replaced_duplicate_and_unregistered_roots(self):
        entries = runner.load_manifest()
        for mutation in ('missing-baseline', 'missing-extension', 'renamed-root',
                         'moved-source', 'duplicate', 'unregistered'):
            bad = copy.deepcopy(entries)
            if mutation in ('missing-baseline', 'missing-extension'):
                roots = (ORIGINAL_CONTROLLED_BASELINE if mutation == 'missing-baseline'
                         else CONTROLLED_EXTENSIONS)
                index = next(i for i, e in enumerate(bad)
                             if (e['package'], e['test'], e['source']) in roots)
                bad.pop(index)
            elif mutation == 'renamed-root':
                bad[0]['test'] += 'Replacement'
            elif mutation == 'moved-source':
                bad[0]['source'] = 'pkg/api/replacement_test.go'
            elif mutation == 'duplicate':
                bad.append(copy.deepcopy(bad[0]))
            else:
                bad.append(entry())
            with self.subTest(mutation=mutation), self.assertRaises(AssertionError):
                assert_controlled_manifest(bad)

    def load_data(self, data):
        with tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'manifest.json'
            path.write_text(json.dumps(data))
            return runner.load_manifest(path)

    def test_manifest_rejects_invalid_version_empty_duplicates_identifiers_source(self):
        base = {'schema_version': 1, 'controlled': self.entries}
        mutations = [None, {}, dict(base, schema_version=2), dict(base, schema_version=True),
                     dict(base, controlled=[]), dict(base, controlled=self.entries * 2)]
        for field, value in [('test', 'TestControlled/sub'), ('test', 'Test$Oops'), ('package', './pkg/../bad'),
                             ('rationale', ''), ('source', '/tmp/x_test.go'), ('source', 'pkg/b/x_test.go')]:
            data = copy.deepcopy(base)
            data['controlled'][0][field] = value
            mutations.append(data)
        for value in mutations:
            with self.subTest(value=value), self.assertRaises(runner.TierError):
                self.load_data(value)

    def test_stale_unknown_bad_regex_and_empty_selection(self):
        with self.assertRaisesRegex(runner.TierError, 'stale'):
            runner.build_selection(self.packages, [entry(name='TestAbsent')], 'fast')
        for kwargs in ({'package': './pkg/missing'}, {'run': '['}, {'run': '^Missing$'},
                       {'count': 0}, {'count': -1}, {'count': True}):
            with self.subTest(kwargs=kwargs), self.assertRaises(runner.TierError):
                self.selection(**kwargs)
        with self.assertRaisesRegex(runner.TierError, 'empty'):
            self.selection('controlled', package='./pkg/b')
        with self.assertRaisesRegex(runner.TierError, 'empty'):
            self.selection(package='./pkg/empty')

    def test_count_and_run_narrow_and_forward_exact_selectors(self):
        report = self.selection(run='Controlled|Guard', count=3)
        self.assertEqual(report['selected_roots']['./pkg/a'], ['TestGuard'])
        argv = report['commands'][0]['argv']
        self.assertIn('-count=3', argv)
        self.assertEqual(argv[argv.index('-run') + 1], '^(TestGuard)$')
        controlled = self.selection('controlled', run='^TestControlled$', count=2)
        self.assertIn('-count=2', controlled['commands'][0]['argv'])
        self.assertEqual(controlled['selected_roots'], {'./pkg/a': ['TestControlled']})
        for value in ['0', '-2', 'x']:
            with self.assertRaises(argparse.ArgumentTypeError):
                runner.positive_count(value)
        self.assertEqual(runner.positive_count('4'), 4)

    def evidence(self, tier='fast', **kwargs):
        report = self.selection(tier, package='./pkg/a', **kwargs)
        return runner.Evidence(report['commands'][0], report, self.packages)

    def test_excluded_runtime_event_fails(self):
        identity = self.packages['./pkg/a']['import_path']
        for name in ('TestControlled', 'TestControlled/child/grandchild'):
            with self.subTest(name=name), self.assertRaisesRegex(runner.TierError, 'excluded'):
                self.evidence().feed(event(identity, 'run', name))
        ev = runner.Evidence(self.selection()['commands'][1], self.selection(), self.packages)
        ev.feed(event(self.packages['./pkg/b']['import_path'], 'run', 'TestControlled'))

    def test_controlled_missing_or_skipped_root_fails(self):
        identity = self.packages['./pkg/a']['import_path']
        for status in (None, 'skip', 'fail'):
            ev = self.evidence('controlled')
            if status:
                ev.feed(event(identity, 'run', 'TestControlled'))
                ev.feed(event(identity, status, 'TestControlled'))
            ev.feed(event(identity, 'pass'))
            with self.subTest(status=status), self.assertRaises(runner.TierError):
                ev.validate(0)
        ev = self.evidence('controlled', count=2)
        for _ in range(2):
            ev.feed(event(identity, 'run', 'TestControlled'))
            ev.feed(event(identity, 'pass', 'TestControlled', Elapsed=.1))
        ev.feed(event(identity, 'pass', Elapsed=.5))
        ev.validate(0)
        self.assertEqual(len(ev.tests), 2)

    def test_malformed_missing_completion_failed_and_canceled_commands(self):
        identity = self.packages['./pkg/a']['import_path']
        for output in ('not-json\n', '{}\n', event(identity, 'run', 'TestGuard'),
                       event(identity, 'output', Output='[no tests to run]\n'),
                       event(identity, 'pass')):
            process = FakeProcess(output)
            with contextlib.redirect_stdout(io.StringIO()), mock.patch.object(runner.ProcessRegistry, 'terminate', lambda self, p: p.terminate()):
                report = self.selection(package='./pkg/a')
                result = runner.execute_command(report['commands'][0], report, self.packages, runner.ROOT,
                                                runner.ProcessRegistry(), popen=lambda *a, **k: process)
            self.assertTrue(result['errors'])
        for code in (1, -signal.SIGTERM):
            ev = self.evidence()
            ev.feed(event(identity, 'run', 'TestGuard'))
            ev.feed(event(identity, 'pass', 'TestGuard'))
            ev.feed(event(identity, 'pass'))
            with self.assertRaisesRegex(runner.TierError, 'failed/canceled'):
                ev.validate(code)

    def test_no_test_packages_allowed_only_from_discovery(self):
        report = self.selection()
        command = {'argv': [], 'packages': ['./pkg/empty']}
        ev = runner.Evidence(command, report, self.packages)
        ev.feed(event(self.packages['./pkg/empty']['import_path'], 'skip', Output='[no test files]'))
        ev.validate(0)
        ev = self.evidence()
        ev.feed(event(self.packages['./pkg/a']['import_path'], 'skip'))
        with self.assertRaises(runner.TierError):
            ev.validate(0)

    def test_event_schema_unknown_package_duplicate_completion(self):
        for line in ('[]', '{"Action":"surprise","Package":"p"}', event('p', 'pass', Elapsed=-1),
                     event('p', 'run', Test=[])):
            with self.subTest(line=line), self.assertRaises(runner.TierError):
                runner.decode_event(line)
        with self.assertRaises(runner.TierError):
            self.evidence().feed(event('unknown', 'pass'))
        ev = self.evidence()
        identity = self.packages['./pkg/a']['import_path']
        ev.feed(event(identity, 'pass'))
        with self.assertRaises(runner.TierError):
            ev.feed(event(identity, 'pass'))

    def test_discovery_grouped_argv_no_bodies_and_no_test_identity(self):
        calls = []
        listing = [{'Dir': str(runner.ROOT / p[2:]), 'ImportPath': info['import_path'],
                    'TestGoFiles': ['fixture_test.go'] if info['has_test_files'] else []}
                   for p, info in self.packages.items()]
        output = ''.join(event(info['import_path'], 'output', Output='\n'.join(info['tests']) + '\n') +
                         event(info['import_path'], 'pass' if info['has_test_files'] else 'skip')
                         for info in self.packages.values())
        def capture(argv, root):
            calls.append(argv)
            return ''.join(json.dumps(v) + '\n' for v in listing) if argv[1] == 'list' else output
        self.assertEqual(runner.discover(capture=capture), self.packages)
        self.assertEqual(len(calls), 2)
        self.assertEqual(calls[0], ['go', 'list', '-json', './...'])
        self.assertEqual(calls[1][:5], ['go', 'test', '-json', '-list', '^Test'])
        for suffix in ('garbage\n', event(listing[0]['ImportPath'], 'run', 'TestGuard')):
            with self.assertRaises(runner.TierError):
                runner.discover(capture=lambda argv, root: ''.join(json.dumps(v) for v in listing) if argv[1] == 'list' else suffix)
        with self.assertRaisesRegex(runner.TierError, 'missing'):
            runner.discover(capture=lambda argv, root: ''.join(json.dumps(v) for v in listing) if argv[1] == 'list' else '')

    def test_capture_subprocess_argv_and_failures(self):
        with mock.patch.object(runner.subprocess, 'run', return_value=subprocess.CompletedProcess([], 0, 'ok', '')) as call:
            self.assertEqual(runner.checked_capture(['go', 'list', './...'], runner.ROOT), 'ok')
            self.assertNotIn('shell', call.call_args.kwargs)
            self.assertEqual(call.call_args.args[0], ['go', 'list', './...'])
        with mock.patch.object(runner.subprocess, 'run', return_value=subprocess.CompletedProcess([], 1, '', 'bad')):
            with self.assertRaises(runner.TierError):
                runner.checked_capture(['go', 'list'], runner.ROOT)

    def test_list_reports_without_execution_and_invalid_count(self):
        with mock.patch.object(runner, 'load_manifest', return_value=self.entries), mock.patch.object(runner, 'discover', return_value=self.packages), mock.patch.object(runner, 'execute') as execute:
            with contextlib.redirect_stdout(io.StringIO()) as output:
                self.assertEqual(runner.main(['controlled', '--list']), 0)
            report = json.loads(output.getvalue())
            self.assertTrue(report['list_only'])
            self.assertEqual(report['selected_roots'], {'./pkg/a': ['TestControlled']})
            execute.assert_not_called()
        with contextlib.redirect_stderr(io.StringIO()), self.assertRaises(SystemExit):
            runner.main(['fast', '--count', '0'])

    def test_canceled_registry_prevents_start(self):
        registry = runner.ProcessRegistry()
        registry.cancel()
        report = self.selection(package='./pkg/a')
        popen = mock.Mock()
        result = runner.execute_command(report['commands'][0], report, self.packages, runner.ROOT, registry, popen)
        self.assertIn('canceled', result['errors'][0])
        popen.assert_not_called()

    def test_registry_terminates_process_group_and_escalates(self):
        process = FakeProcess('')
        with mock.patch.object(runner.os, 'killpg') as killpg:
            runner.ProcessRegistry().terminate(process)
            killpg.assert_called_once_with(process.pid, signal.SIGTERM)
        process = FakeProcess('')
        with mock.patch.object(process, 'wait', side_effect=[subprocess.TimeoutExpired('go', 3), -9]), mock.patch.object(runner.os, 'killpg') as killpg:
            runner.ProcessRegistry().terminate(process)
            self.assertEqual([call.args[1] for call in killpg.call_args_list], [signal.SIGTERM, signal.SIGKILL])

    def test_coverage_merge_preserves_blocks(self):
        with tempfile.TemporaryDirectory() as tmp:
            a, b, out = [Path(tmp) / name for name in ('a', 'b', 'out')]
            a.write_text('mode: atomic\nz.go:2.1,3.2 2 4\na.go:1.1,1.3 1 0\n')
            b.write_text('mode: atomic\nz.go:2.1,3.2 2 6\nb.go:1.1,2.3 3 2\n')
            runner.merge_coverage([(a, False), (b, False)], out)
            self.assertEqual(out.read_text(), 'mode: atomic\na.go:1.1,1.3 1 0\nb.go:1.1,2.3 3 2\nz.go:2.1,3.2 2 10\n')

    def test_coverage_mismatch_malformed_missing_and_atomic_preservation(self):
        with tempfile.TemporaryDirectory() as tmp:
            a, b, out = [Path(tmp) / name for name in ('a', 'b', 'out')]
            a.write_text('mode: atomic\na.go:1.1,1.2 1 1\n')
            out.write_text('previous valid output')
            for content in ('mode: count\n', '', 'mode: atomic\ninvalid\n',
                            'mode: atomic\na.go:1.1,1.2 2 4\n',
                            'mode: atomic\na.go:0.1,1.2 1 4\n',
                            'mode: atomic\na.go:1.1,1.2 1 -1\n',
                            'mode: atomic\na.go:1.1,1.2 1 4\na.go:1.1,1.2 1 4\n'):
                b.write_text(content)
                with self.subTest(content=content), self.assertRaises(runner.TierError):
                    runner.merge_coverage([(a, False), (b, False)], out)
                self.assertEqual(out.read_text(), 'previous valid output')
            b.unlink()
            with self.assertRaisesRegex(runner.TierError, 'missing'):
                runner.merge_coverage([(b, False)], out)
            runner.merge_coverage([(b, True)], out)
            self.assertEqual(out.read_text(), 'mode: atomic\n')

    def test_execute_interruption_records_failure_and_cleans_children(self):
        report = self.selection(package='./pkg/a')
        future = mock.Mock()
        future.result.side_effect = [KeyboardInterrupt(), {'exit_code': -15, 'errors': ['canceled'], 'packages': {}, 'tests': []}]
        pool = mock.Mock()
        pool.submit.return_value = future
        with mock.patch.object(runner.concurrent.futures, 'ThreadPoolExecutor', return_value=pool), mock.patch.object(runner.ProcessRegistry, 'cancel') as cancel:
            self.assertFalse(runner.execute(report, self.packages))
            cancel.assert_called_once()
        self.assertIn('interrupted', report['errors'][0])
        self.assertEqual(report['commands'][0]['exit_code'], -15)
        pool.shutdown.assert_called_once_with(wait=True, cancel_futures=True)

    def test_failure_report_does_not_claim_success(self):
        with tempfile.TemporaryDirectory() as tmp, mock.patch.object(runner, 'load_manifest', side_effect=runner.TierError('stale fixture')), contextlib.redirect_stderr(io.StringIO()):
            report = Path(tmp) / 'report.json'
            self.assertEqual(runner.main(['fast', '--report', str(report)]), 1)
            data = json.loads(report.read_text())
            self.assertFalse(data['success'])
            self.assertIn('stale fixture', data['errors'])

    def test_execute_at_most_two_groups_coverage_and_cleanup(self):
        report = self.selection()
        gate, lock = threading.Event(), threading.Lock()
        active = [0, 0]
        temporary_paths = []
        def fake_command(command, report, packages, root, registry):
            with lock:
                active[0] += 1
                active[1] = max(active)
                if active[0] == 2:
                    gate.set()
            self.assertTrue(gate.wait(3))
            coverage_arg = next(v for v in command['argv'] if v.startswith('-coverprofile='))
            profile = Path(coverage_arg.split('=', 1)[1])
            temporary_paths.append(profile)
            profile.write_text('mode: atomic\na.go:1.1,1.2 1 1\n')
            with lock:
                active[0] -= 1
            return {'exit_code': 0, 'errors': [], 'packages': {p: {'status': 'pass'} for p in command['packages']}, 'tests': []}
        with tempfile.TemporaryDirectory() as tmp, mock.patch.object(runner, 'execute_command', side_effect=fake_command):
            coverage = Path(tmp) / 'merged'
            self.assertTrue(runner.execute(report, self.packages, coverage=coverage))
            self.assertEqual(active[1], 2)
            self.assertIn('1 2', coverage.read_text())
            self.assertEqual(report['coverage_path'], str(coverage.resolve()))
            self.assertGreaterEqual(report['wall_seconds'], 0)
        self.assertTrue(all(not p.exists() for p in temporary_paths))


class PreparationTests(TierSelectorTests):
    def test_coverage_discovery_matches_execution_instrumentation(self):
        calls = []
        p = './pkg/a'
        identity = self.packages[p]['import_path']
        def capture(argv, root):
            calls.append(argv)
            if argv[1] == 'list':
                return json.dumps({'Dir': str(root / 'pkg/a'), 'ImportPath': identity,
                                   'TestGoFiles': ['a_test.go']})
            return event(identity, 'output', Output='TestGuard\n') + event(identity, 'pass')
        packages = runner.discover(capture=capture, coverage=True)
        self.assertEqual(packages[p]['tests'], ['TestGuard'])
        self.assertIn('-covermode=atomic', calls[1])
        self.assertFalse(any(a.startswith('-coverprofile') for a in calls[1]))
        self.assertIn('-list', calls[1])
        calls.clear()
        runner.discover(capture=capture)
        self.assertNotIn('-covermode=atomic', calls[1])

    def test_discovery_timing_records_both_commands(self):
        identity = 'example.test/a'
        def capture(argv, root):
            return (json.dumps({'Dir': str(root / 'pkg/a'), 'ImportPath': identity})
                    if argv[1] == 'list' else event(identity, 'skip'))
        timings = {}
        with mock.patch.object(runner.time, 'monotonic', side_effect=[0, 1, 3, 4, 7, 8]):
            runner.discover(capture=capture, timings=timings)
        self.assertEqual(timings, {'go_list_seconds': 2, 'test_list_seconds': 3, 'discovery_seconds': 8})
        for fail_stage, clock, expected in [('list', [0, 1, 3, 4], (2, 0, 4)),
                                            ('test', [0, 1, 3, 4, 7, 8], (2, 3, 8))]:
            def failing(argv, root):
                if argv[1] == fail_stage:
                    raise runner.TierError('discovery fixture failure')
                return capture(argv, root)
            with mock.patch.object(runner.time, 'monotonic', side_effect=clock), self.assertRaises(runner.TierError):
                runner.discover(capture=failing, timings=timings)
            self.assertEqual(tuple(timings[k] for k in ('go_list_seconds', 'test_list_seconds', 'discovery_seconds')), expected)

    def scheduled_selection(self):
        paths = ['./pkg/api', './pkg/daemon', './pkg/launcher', './pkg/store/entstore', './pkg/ordinary']
        packages = {p: package(p, ['TestControlled' + str(i), 'TestGuard']) for i, p in enumerate(paths)}
        entries = [entry(p, 'TestControlled' + str(i)) for i, p in enumerate(paths[:-1])]
        return runner.build_selection(packages, entries, 'fast'), packages

    def test_schedule_starts_ordinary_and_entstore_first(self):
        report, packages = self.scheduled_selection()
        original = list(report['commands'])
        started = []
        barrier = threading.Barrier(2)
        lock = threading.Lock()
        def fake(command, report, packages, root, registry):
            with lock:
                started.append(command['packages'])
                first_pair = len(started) <= 2
            if first_pair:
                barrier.wait(timeout=3)
            return {'exit_code': 0, 'errors': [], 'packages': {}, 'tests': []}
        with mock.patch.object(runner, 'execute_command', side_effect=fake):
            self.assertTrue(runner.execute(report, packages))
        self.assertEqual({tuple(p) for p in started[:2]}, {('./pkg/ordinary',), ('./pkg/store/entstore',)})
        self.assertEqual(report['commands'], original)
        self.assertEqual([c['submission_rank'] for c in report['commands']], [2, 4, 3, 0, 1])
        unknown = [{'argv': ['go', 'test', '-run', '^Test$'], 'packages': [p]} for p in ['./pkg/z', './pkg/y']]
        self.assertEqual(sorted(unknown, key=runner.command_schedule_order), unknown)

    def test_schedule_result_mapping_and_interruption(self):
        for interrupt in (False, True):
            report, packages = self.scheduled_selection()
            pool = mock.Mock()
            def submit(fn, command, *args):
                future = mock.Mock()
                p = command['packages'][0]
                result = {'exit_code': 0, 'errors': [], 'packages': {p: {'status': 'pass'}},
                          'tests': [{'package': p}]}
                future.result.side_effect = ([KeyboardInterrupt(), result] if interrupt and p == './pkg/ordinary' else [result])
                return future
            pool.submit.side_effect = submit
            with mock.patch.object(runner.concurrent.futures, 'ThreadPoolExecutor', return_value=pool), mock.patch.object(runner.ProcessRegistry, 'cancel'):
                self.assertEqual(runner.execute(report, packages), not interrupt)
            self.assertEqual(set(report['packages']), set(packages))
            self.assertEqual(len(report['observed_tests']), len(packages))
            self.assertTrue(all(c['exit_code'] == 0 for c in report['commands']))

    def test_command_timing_success_failure_and_cancel(self):
        identity = self.packages['./pkg/a']['import_path']
        output = (event(identity, 'start') + event(identity, 'run', 'TestGuard') +
                  event(identity, 'pass', 'TestGuard') + event(identity, 'pass'))
        for code in (0, 1):
            report = self.selection(package='./pkg/a')
            registry = runner.ProcessRegistry()
            registry.campaign_origin = 10
            command = report['commands'][0]
            command['submitted_offset_seconds'] = 1
            with mock.patch.object(runner.time, 'monotonic', side_effect=[12, 13, 16]), contextlib.redirect_stdout(io.StringIO()), mock.patch.object(registry, 'terminate', side_effect=lambda p: p.terminate()):
                result = runner.execute_command(command, report, self.packages, runner.ROOT, registry,
                                                popen=lambda *a, **k: FakeProcess(output, code))
            self.assertEqual(result['timings'], {'start_offset_seconds': 2, 'end_offset_seconds': 6,
                             'queue_seconds': 1, 'elapsed_seconds': 4, 'first_package_start_offset_seconds': 3,
                             'preparation_seconds': 1})
            self.assertEqual(bool(result['errors']), bool(code))
        registry.cancelled.set()
        with mock.patch.object(runner.time, 'monotonic', return_value=17):
            result = runner.execute_command(command, report, self.packages, runner.ROOT, registry)
        self.assertIsNone(result['timings']['start_offset_seconds'])
        self.assertIsNone(result['timings']['elapsed_seconds'])
        self.assertIsNone(result['timings']['preparation_seconds'])
        self.assertEqual(result['timings']['queue_seconds'], 6)
        with mock.patch.object(runner.time, 'monotonic', side_effect=[18, 19]):
            result = runner.execute_command(command, report, self.packages, runner.ROOT, runner.ProcessRegistry(),
                                            popen=mock.Mock(side_effect=OSError('launch failed')))
        self.assertIsNone(result['timings']['start_offset_seconds'])
        self.assertIsNone(result['timings']['preparation_seconds'])
        self.assertTrue(result['errors'])

    def test_timing_report_rejects_invalid_stages_overlap_and_missing_evidence(self):
        report, packages = self.scheduled_selection()
        report['wall_seconds'] = 5
        report['timings'] = {'go_list_seconds': 1, 'test_list_seconds': 2, 'discovery_seconds': 3,
                             'selection_seconds': 1, 'execution_seconds': 5,
                             'coverage_merge_seconds': 0, 'total_seconds': 9}
        report['packages'] = {p: {'status': 'pass'} for p in packages}
        for rank, c in enumerate(report['commands']):
            c.update(submission_rank=rank, submitted_offset_seconds=rank, exit_code=0, errors=[],
                     timings={'start_offset_seconds': rank, 'end_offset_seconds': rank + 1,
                              'queue_seconds': 0, 'elapsed_seconds': 1,
                              'first_package_start_offset_seconds': None, 'preparation_seconds': None})
        assert_timing_report(report)
        for mutation in ('nan', 'negative', 'total', 'discovery', 'rank', 'completion', 'overlap', 'unobserved'):
            bad = copy.deepcopy(report)
            if mutation == 'nan':
                bad['timings']['go_list_seconds'] = float('nan')
            elif mutation == 'negative':
                bad['commands'][0]['timings']['queue_seconds'] = -1
            elif mutation == 'total':
                bad['timings']['total_seconds'] = 5
            elif mutation == 'discovery':
                bad['timings']['discovery_seconds'] = 1
            elif mutation == 'rank':
                bad['commands'][1]['submission_rank'] = 0
            elif mutation == 'completion':
                bad['packages'].clear()
            elif mutation == 'unobserved':
                bad['commands'][0]['timings']['preparation_seconds'] = 0
            else:
                for c in bad['commands'][:3]:
                    c['submitted_offset_seconds'] = 0
                    c['timings'].update(start_offset_seconds=0, end_offset_seconds=1, elapsed_seconds=1)
            with self.subTest(mutation=mutation), self.assertRaises((AssertionError, KeyError)):
                assert_timing_report(bad)
        canceled = report['commands'][0]
        canceled.update(exit_code=None, errors=['canceled'])
        canceled['timings'].update(start_offset_seconds=None, elapsed_seconds=None, queue_seconds=1)
        assert_timing_report(report)

    def test_schedule_collects_canceled_future(self):
        report = self.selection(package='./pkg/a')
        future = runner.concurrent.futures.Future()
        future.cancel()
        pool = mock.Mock()
        pool.submit.return_value = future
        with mock.patch.object(runner.concurrent.futures, 'ThreadPoolExecutor', return_value=pool):
            self.assertFalse(runner.execute(report, self.packages))
        command = report['commands'][0]
        self.assertIsNone(command['exit_code'])
        self.assertIsNone(command['timings']['start_offset_seconds'])
        assert_timing_report(report)

    def test_total_timing_includes_discovery(self):
        clock = iter([0, 3, 4, 9])
        def discover(**kwargs):
            self.assertTrue(kwargs['coverage'])
            kwargs['timings'].update(go_list_seconds=1, test_list_seconds=2, discovery_seconds=3)
            return self.packages
        def execute(report, packages, coverage):
            report['timings'].update(execution_seconds=4, coverage_merge_seconds=0)
            report['wall_seconds'] = 4
            return True
        with mock.patch.object(runner.time, 'monotonic', side_effect=lambda: next(clock)), mock.patch.object(runner, 'load_manifest', return_value=self.entries), mock.patch.object(runner, 'discover', side_effect=discover), mock.patch.object(runner, 'execute', side_effect=execute), contextlib.redirect_stderr(io.StringIO()), tempfile.TemporaryDirectory() as tmp:
            path = Path(tmp) / 'report.json'
            self.assertEqual(runner.main(['fast', '--coverage', str(Path(tmp) / 'cover'), '--report', str(path)]), 0)
            report = json.loads(path.read_text())
        self.assertGreater(report['timings']['total_seconds'], report['wall_seconds'])
        self.assertGreaterEqual(report['timings']['total_seconds'], sum(report['timings'][k] for k in ('discovery_seconds', 'selection_seconds', 'execution_seconds', 'coverage_merge_seconds')))


class ReportAcceptanceTests(unittest.TestCase):
    def setUp(self):
        self.entries = runner.load_manifest()
        self.packages = {}
        for e in self.entries:
            self.packages.setdefault(e['package'], package(e['package']))['tests'].append(e['test'])
        for p, names in FAST_SENTINELS.items():
            self.packages.setdefault(p, package(p))['tests'].extend(names)
        self.packages['./pkg/no_tests'] = package('./pkg/no_tests', files=False)
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.coverage = Path(self.temporary.name) / 'fast.cover'
        self.coverage.write_text('mode: atomic\na.go:1.1,2.2 1 1\n')
        self.report = runner.build_selection(self.packages, self.entries, 'fast')
        self.report.update(success=True, list_only=False, coverage_path=str(self.coverage.resolve()))
        self.report['packages'] = {p: {'status': 'pass' if info['has_test_files'] else 'skip'}
                                   for p, info in self.packages.items()}
        self.report['observed_tests'] = [
            {'package': p, 'test': name, 'status': 'pass', 'elapsed': .01}
            for p, names in FAST_SENTINELS.items() for name in names]
        self.report['timings'] = dict(go_list_seconds=1, test_list_seconds=2,
                                     discovery_seconds=3, selection_seconds=1,
                                     execution_seconds=len(self.report['commands']),
                                     coverage_merge_seconds=0, total_seconds=4 + len(self.report['commands']))
        self.report['wall_seconds'] = len(self.report['commands'])
        for index, command in enumerate(self.report['commands']):
            command.update(exit_code=0, errors=[], submission_rank=index,
                           submitted_offset_seconds=0,
                           timings=dict(start_offset_seconds=index,
                                        end_offset_seconds=index + 1,
                                        queue_seconds=index, elapsed_seconds=1,
                                        first_package_start_offset_seconds=index + .1,
                                        preparation_seconds=.1))

    def test_complete_fast_report_accepts_real_named_sentinels_and_coverage(self):
        assert_fast_report(self.report, self.entries, self.coverage)
        assert_timing_report(self.report)

    def test_fast_acceptance_requires_stage_timings_and_submission_evidence(self):
        for mutation in ('missing-stage', 'missing-rank', 'missing-command-timing'):
            report = copy.deepcopy(self.report)
            if mutation == 'missing-stage':
                del report['timings']['discovery_seconds']
            elif mutation == 'missing-rank':
                del report['commands'][0]['submission_rank']
            else:
                del report['commands'][0]['timings']
            with self.subTest(mutation=mutation), self.assertRaises(KeyError):
                assert_timing_report(report)

    def test_confirmed_no_test_package_accepts_pass_or_skip_but_not_failure(self):
        for status in ('pass', 'skip', 'fail'):
            report = copy.deepcopy(self.report)
            report['packages']['./pkg/no_tests']['status'] = status
            with self.subTest(status=status):
                if status == 'fail':
                    with self.assertRaises(AssertionError):
                        assert_fast_report(report, self.entries, self.coverage)
                else:
                    assert_fast_report(report, self.entries, self.coverage)
        report = copy.deepcopy(self.report)
        report['packages']['./pkg/api']['status'] = 'skip'
        with self.assertRaises(AssertionError):
            assert_fast_report(report, self.entries, self.coverage)

    def test_report_rejects_controlled_roots_and_nested_descendants(self):
        e = self.entries[0]
        for suffix in ('', '/child/grandchild'):
            report = copy.deepcopy(self.report)
            report['observed_tests'].append({'package': e['package'], 'test': e['test'] + suffix, 'status': 'pass'})
            with self.subTest(suffix=suffix), self.assertRaisesRegex(AssertionError, 'controlled root/descendant'):
                assert_fast_report(report, self.entries, self.coverage)

    def test_report_rejects_missing_skipped_and_failed_sentinels(self):
        for status in (None, 'skip', 'fail'):
            report = copy.deepcopy(self.report)
            if status is None:
                report['observed_tests'].pop(0)
            else:
                report['observed_tests'][0]['status'] = status
            with self.subTest(status=status), self.assertRaises(AssertionError):
                assert_fast_report(report, self.entries, self.coverage)

    def test_report_rejects_failed_missing_packages_commands_and_list_only(self):
        for mutation in ('failed-package', 'missing-package', 'failed-command', 'list-only', 'errors', 'selection'):
            report = copy.deepcopy(self.report)
            if mutation == 'failed-package':
                report['packages']['./pkg/api']['status'] = 'fail'
            elif mutation == 'missing-package':
                del report['packages']['./pkg/api']
            elif mutation == 'failed-command':
                report['commands'][0]['exit_code'] = 1
            elif mutation == 'list-only':
                report['list_only'] = True
            elif mutation == 'errors':
                report['errors'].append('incomplete execution')
            else:
                report['selected_roots']['./pkg/api'].pop()
            with self.subTest(mutation=mutation), self.assertRaises(AssertionError):
                assert_fast_report(report, self.entries, self.coverage)

    def test_report_rejects_invalid_empty_unexecuted_or_missing_coverage(self):
        for content in ('mode: count\na.go:1.1,2.2 1 1\n', 'mode: atomic\n',
                        'mode: atomic\na.go:1.1,2.2 1 0\n', 'mode: atomic\ninvalid\n'):
            self.coverage.write_text(content)
            with self.subTest(content=content), self.assertRaises((AssertionError, runner.TierError)):
                assert_fast_report(self.report, self.entries, self.coverage)
        self.coverage.unlink()
        with self.assertRaises(runner.TierError):
            assert_fast_report(self.report, self.entries, self.coverage)

    def test_controlled_listing_requires_all_registered_discovered_roots(self):
        report = runner.build_selection(self.packages, self.entries, 'controlled')
        report.update(success=True, list_only=True)
        assert_controlled_listing(report, self.entries)
        report['selected_roots']['./pkg/api'].pop()
        with self.assertRaises(AssertionError):
            assert_controlled_listing(report, self.entries)


@unittest.skipUnless(os.environ.get('ASTONISH_TESTTIERS_BEHAVIOR') == '1',
                     'set ASTONISH_TESTTIERS_BEHAVIOR=1 for real Go subprocess proofs')
class RealGoPreparationTests(unittest.TestCase):
    """Self-contained modules: never use the repository cache or run its Go suite."""

    def setUp(self):
        temporary = tempfile.TemporaryDirectory(prefix='astonish-testtiers-go-')
        self.addCleanup(temporary.cleanup)
        self.root = Path(temporary.name).resolve()
        self.cache = self.root / 'cache'
        self.cache.mkdir()
        self.env = dict(os.environ, GOCACHE=str(self.cache), GOWORK='off', GOFLAGS='',
                        GOTOOLCHAIN='local', GOPROXY='off', GOSUMDB='off')
        (self.root / 'go.mod').write_text('module example.test/preparation\n\ngo 1.24\n')

    def run_go(self, argv):
        result = subprocess.run(argv, cwd=self.root, env=self.env, text=True,
                                stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                check=False, timeout=180)
        self.assertEqual(result.returncode, 0,
                         f'{argv}\n{result.stdout}\n{result.stderr}')
        if argv[1] == 'test' and '-json' in argv and '-x' in argv:
            # New Go versions encode -x diagnostics as build-output JSON on
            # stdout (older versions use stderr). These events arise only from
            # our diagnostic -x and have ImportPath rather than Package.
            output, diagnostics = [], []
            for line in result.stdout.splitlines():
                item = json.loads(line)
                if item.get('Action') == 'build-output' and 'Package' not in item:
                    diagnostics.append(item['Output'])
                else:
                    output.append(line)
            result.stdout = '\n'.join(output) + '\n'
            result.stderr += ''.join(diagnostics)
        return result

    def fixture_compiles(self, trace, identity):
        # Match actual compiler argv and exact -p identity, not dependency builds,
        # linker importcfg text, shell echoes, or substrings of another package.
        matches = []
        for line in trace.splitlines():
            if not line.strip():
                continue
            argv = shlex.split(line)
            if (argv and Path(argv[0]).name in ('compile', 'compile.exe') and
                    '-p' in argv and argv[argv.index('-p') + 1] == identity):
                matches.append(argv)
        return matches

    def test_real_coverage_discovery_reuses_build_and_runs_no_bodies(self):
        fixture = self.root / 'fixture'
        fixture.mkdir()
        (fixture / 'guard.go').write_text('package fixture\nfunc Value() int { return 7 }\n')
        (fixture / 'guard_test.go').write_text('''package fixture
import ("os"; "testing")
func TestGuard(t *testing.T) {
    f, err := os.OpenFile(os.Getenv("GUARD_MARKER"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
    if err != nil { t.Fatal(err) }
    if _, err := f.WriteString("ran\\n"); err != nil { t.Fatal(err) }
    if err := f.Close(); err != nil { t.Fatal(err) }
    if Value() != 7 { t.Fatal("wrong value") }
}
''')
        marker = self.root / 'guard.marker'
        self.env['GUARD_MARKER'] = str(marker)
        traces = []
        def capture(argv, root):
            self.assertEqual(root, self.root)
            traced = argv[:2] + ['-x'] + argv[2:] if argv[1] == 'test' else argv
            result = self.run_go(traced)
            if argv[1] == 'test':
                traces.append(result.stderr)
            return result.stdout
        identity = 'example.test/preparation/fixture'
        expected = {'./fixture': {'import_path': identity, 'tests': ['TestGuard'],
                                 'has_test_files': True}}
        # Existing non-coverage listing remains valid and runs no test bodies.
        self.assertEqual(runner.discover(root=self.root, capture=capture), expected)
        self.assertFalse(marker.exists(), 'non-coverage discovery ran a body')
        discovered = runner.discover(root=self.root, capture=capture, coverage=True)
        self.assertEqual(discovered, expected)
        self.assertFalse(marker.exists(), 'coverage discovery ran a body')
        self.assertTrue(self.fixture_compiles(traces[-1], identity),
                        'coverage listing never compiled the exact fixture package')
        report = runner.build_selection(discovered, [], 'fast', count=1)
        command = report['commands'][0]
        self.assertIn('-count=1', command['argv'])
        for iteration in (1, 2):
            profile = self.root / f'guard-{iteration}.cover'
            argv = command['argv'][:2] + ['-x', '-covermode=atomic',
                    f'-coverprofile={profile}'] + command['argv'][2:]
            result = self.run_go(argv)
            evidence = runner.Evidence(command, report, discovered)
            for line in result.stdout.splitlines():
                evidence.feed(line)
            evidence.validate(result.returncode)
            self.assertEqual(evidence.tests[0]['status'], 'pass')
            self.assertEqual(marker.read_text(), 'ran\n' * iteration,
                             'count=1 did not rerun the test body')
            self.assertEqual(self.fixture_compiles(result.stderr, identity), [],
                             'coverage execution recompiled the fixture package')
            self.assertTrue(profile.is_file(), 'coverage profile absent')
            runner.merge_coverage([(profile, False)], self.root / 'validated.cover')
            blocks = profile.read_text().splitlines()[1:]
            self.assertTrue(blocks, 'coverage contains no fixture statements')
            self.assertTrue(any(int(line.rsplit(' ', 1)[1]) > 0 for line in blocks),
                            'coverage contains no executed fixture statements')

    def test_cached_build_refreshes_embedded_asset(self):
        source = self.root / 'main.go'
        source.write_text('''package main
import (_ "embed"; "fmt")
//go:embed asset.txt
var asset string
func main() { fmt.Print(asset) }
''')
        original_source = source.read_bytes()
        asset = self.root / 'asset.txt'
        binary = self.root / ('embed-proof.exe' if os.name == 'nt' else 'embed-proof')
        for content in ('asset A\n', 'asset B\n'):
            asset.write_text(content)
            self.run_go(['go', 'build', '-o', str(binary), '.'])
            self.assertTrue(binary.is_file(), 'embedded program absent')
            result = subprocess.run([str(binary)], cwd=self.root, env=self.env, text=True,
                                    stdout=subprocess.PIPE, stderr=subprocess.PIPE,
                                    check=False, timeout=10)
            self.assertEqual(result.returncode, 0, result.stderr)
            self.assertEqual(result.stdout, content, 'cached build embedded stale content')
            self.assertEqual(source.read_bytes(), original_source)
        # Both builds share this cache; no go clean or source touch is involved.
        self.assertTrue(any(self.cache.iterdir()), 'build cache was never populated')


class ReviewBuildWiringTests(unittest.TestCase):
    """Dependency-free structural contracts for CI, manual targets and guides."""

    @classmethod
    def setUpClass(cls):
        cls.root = Path(__file__).resolve().parents[2]
        cls.workflow = (cls.root / '.github/workflows/build.yml').read_text()
        cls.makefile = (cls.root / 'Makefile').read_text()

    def test_review_branch_conditions_and_unchanged_full_main_command(self):
        review = "if: github.event_name != 'push' || github.ref != 'refs/heads/main'"
        self.assertIn('      - name: Run tests\n', self.workflow)
        block = re.search(r'      - name: Run tests\n(.*?)\n      - name: Display coverage summary', self.workflow, re.S)
        self.assertIsNotNone(block)
        self.assertIn(review, block.group(1))
        self.assertIn("          TEST_CMD='python3 tests/testtiers/runner.py fast --count 1 --coverage coverage.out --report test-tier-results.json'\n", block.group(1))
        # Main runs the full untagged suite in parallel shards; every package is
        # covered by exactly one of `rest` or a pkg:i/n partition.
        self.assertIn("  full-go-tests:\n", self.workflow)
        self.assertIn("    if: github.event_name == 'push' && github.ref == 'refs/heads/main'\n", self.workflow)
        self.assertIn('TEST_CMD="scripts/ci-go-test-shard.sh \'$SHARD\' -v -timeout=20m -coverprofile=coverage.out -skip \'$DOCKER_ONLY_TESTS\'"', self.workflow)
        matrix = re.search(r"shard: \[(.*?)\]", self.workflow)
        self.assertIsNotNone(matrix)
        shards = [x.strip().strip("'") for x in matrix.group(1).split(',')]
        self.assertIn('rest', shards)
        script = (self.root / 'scripts/ci-go-test-shard.sh').read_text()
        sharded = re.search(r'^SHARDED_PACKAGES="([^"]+)"', script, re.M).group(1).split()
        for package in sharded:
            parts = sorted(s for s in shards if s.startswith(package + ':'))
            with self.subTest(package=package):
                self.assertTrue(parts, 'sharded package has no shards')
                total = int(parts[0].split('/')[-1])
                self.assertEqual(parts, sorted(f'{package}:{i}/{total}' for i in range(1, total + 1)))
        self.assertFalse([s for s in shards if s != 'rest' and s.split(':')[0] not in sharded])
        self.assertIn('fail-fast: false', self.workflow)
        # The full main run skips only physical Docker journeys; each must stay a
        # registered controlled root so its provisioned lane still selects it.
        skip = re.search(r"DOCKER_ONLY_TESTS: '\^\(([A-Za-z0-9_|]+)\)\$'", self.workflow)
        self.assertIsNotNone(skip)
        controlled = {e['test'] for e in runner.load_manifest()}
        for name in skip.group(1).split('|'):
            with self.subTest(skip=name):
                self.assertIn(name, controlled)
        # Selected commands run unchanged inside the privileged Linux runner
        # (root-owned file-service fixtures), and its exit status is preserved.
        self.assertIn('docker build -t astonish-test-runner:ci docker/test-runner', self.workflow)
        self.assertEqual(self.workflow.count('docker run --rm --privileged'), 2)
        self.assertEqual(self.workflow.count('              $TEST_CMD\n            " || status=$?'), 2)
        self.assertEqual(self.workflow.count('          exit "$status"'), 2)
        self.assertIn("branches: ['**']", self.workflow)
        self.assertIn('branches: [main, goadk_migration]', self.workflow)
        self.assertNotIn('continue-on-error', self.workflow)

    def test_selector_checks_and_tier_labeled_optional_report_artifact(self):
        self.assertIn("run: python3 -m unittest discover -s tests/testtiers -p '*_test.py'", self.workflow)
        self.assertEqual(self.workflow.count('run: go tool cover -func=coverage.out | tail -1'), 2)
        self.assertIn('uses: actions/upload-artifact@v7', self.workflow)
        self.assertIn('name: go-test-fast-evidence', self.workflow)
        self.assertIn('go-test-full-evidence-', self.workflow)
        self.assertIn('path: |\n            coverage.out\n            test-tier-results.json\n          if-no-files-found: warn', self.workflow)

    def test_existing_frontend_native_build_extension_and_cache_checks(self):
        for text in ('name: Build\n', 'contents: read', 'runs-on: ubuntu-latest',
                     "node-version: '24'", "cache: 'npm'", 'cache-dependency-path: web/package-lock.json',
                     'npm ci\n          npm run build', 'run: npm test\n        working-directory: web',
                     'go-version-file:', 'cache: true', 'cache-dependency-path: go.sum', 'run: go mod download',
                     'go build -v -o astonish .',
                     'sudo apt-get install -y --no-install-recommends build-essential ripgrep',
                     'make -C pkg/codeintel/native', 'test -f pkg/codeintel/native/dist/libastonish-treesitter.so',
                     'make -C pkg/codeintel/native OUT_DIR=/opt/treesitter',
                     '-e ASTONISH_TREESITTER_LIB=/opt/treesitter/libastonish-treesitter.so',
                     'name: Build Extension', 'cache-dependency-path: extension/package-lock.json',
                     'run: npm run typecheck\n        working-directory: extension',
                     'run: npm test\n        working-directory: extension',
                     'run: npm run build\n        working-directory: extension'):
            with self.subTest(text=text):
                self.assertIn(text, self.workflow)
        self.assertNotIn('go clean -cache', self.workflow)
        self.assertNotIn('touch web/embed.go', self.workflow)
        self.assertLess(self.workflow.index('- name: Build frontend'),
                        self.workflow.index('go build -v -o astonish .'))

    def recipe(self, target):
        match = re.search(r'^' + re.escape(target) + r':[^\n]*\n((?:\t[^\n]*\n)+)', self.makefile, re.M)
        self.assertIsNotNone(match, target)
        return match.group(1)

    def test_manual_targets_full_default_and_existing_tagged_commands(self):
        self.assertIn('test: test-unit', self.makefile)
        self.assertIn('\tgo test ./...\n', self.recipe('test-unit'))
        self.assertIn('cd $(WEB_DIR) && npm test -- --run', self.recipe('test-unit'))
        self.assertIn('.PHONY: test-pr test-pr-native test-pr-linux test-controlled', self.makefile)
        # macOS delegates the identical selection to a Linux container.
        self.assertIn('ifeq ($(shell uname -s),Darwin)\ntest-pr: test-pr-linux\nelse\ntest-pr: test-pr-native\nendif',
                      self.makefile)
        self.assertEqual(self.recipe('test-pr-linux'), '\t./scripts/test-pr-linux.sh\n')
        script = (self.root / 'scripts/test-pr-linux.sh').read_text()
        for line in ('python3 -m unittest discover -s tests/testtiers -p "*_test.py"',
                     'python3 tests/testtiers/runner.py fast --count 1', 'npm test -- --run', '--privileged',
                     'COPYFILE_DISABLE=1'):
            self.assertIn(line, script)
        self.assertEqual(self.recipe('test-pr-native'),
                         "\tpython3 -m unittest discover -s tests/testtiers -p '*_test.py'\n"
                         '\tpython3 tests/testtiers/runner.py fast --count 1\n'
                         '\tcd $(WEB_DIR) && npm test -- --run\n')
        self.assertEqual(self.recipe('test-controlled'), '\tpython3 tests/testtiers/runner.py controlled --count 1\n')
        self.assertIn('go test -tags=pty -timeout=15m ./cmd/astonish/...', self.recipe('test-pty'))
        self.assertIn('go test -tags=integration -count=1 -timeout=10m ./...', self.recipe('test-integration'))
        self.assertIn('golangci-lint run --timeout=5m', self.recipe('lint'))
        self.assertIn('go test -tags=e2e -count=1 -p 1 -timeout=15m', self.recipe('test-e2e'))

    def test_guides_document_preparation_timing_and_cache_limits(self):
        for path in ('docs/TESTING.md', 'docs/architecture/testing.md'):
            with self.subTest(path=path):
                text = (self.root / path).read_text()
                for contract in ('tests/testtiers/manifest.json', '-covermode=atomic', '-count=1',
                                 'two', 'entstore', 'API', 'launcher', 'daemon',
                                 'go_list_seconds', 'test_list_seconds', 'discovery_seconds',
                                 'selection_seconds', 'execution_seconds', 'coverage_merge_seconds',
                                 'total_seconds', 'wall_seconds', 'submission_rank',
                                 'submitted_offset_seconds', 'queue_seconds', 'preparation_seconds',
                                 'first_package_start_offset_seconds', 'start_offset_seconds',
                                 'end_offset_seconds', 'elapsed_seconds', 'null', 'go.sum',
                                 'embedded asset', 'ASTONISH_TESTTIERS_BEHAVIOR=1', 'GOCACHE',
                                 'Linux', 'fresh pushed'):
                    self.assertIn(contract, text)
        architecture = (self.root / 'docs/architecture/testing.md').read_text()
        self.assertIn('`pkg/api`, `pkg/daemon`, `pkg/launcher`, and `pkg/store/entstore`', architecture)

    def test_guides_document_commands_and_reduced_review_coverage(self):
        for path in ('AGENTS.md', 'tests/AGENTS.md', 'docs/TESTING.md', 'docs/architecture/testing.md'):
            with self.subTest(path=path):
                text = (self.root / path).read_text()
                for command in ('make test-pr', 'make test-controlled', 'make test-unit', 'go test ./...'):
                    self.assertIn(command, text)
                self.assertIn('pre-merge integration coverage', text)
                self.assertIn('pre-merge controlled-integration enforcement are deferred', text)
                self.assertIn('manifest.json', text)
                self.assertIn('fast', text)
                self.assertIn('main', text)


if __name__ == '__main__':
    unittest.main()

class SaveFirstLiveEvidenceTests(unittest.TestCase):
    def test_live_evidence_requires_all_live_roots(self):
        script = Path(__file__).resolve().parents[1] / 'scenarios' / 'bot-files-ui.mjs'
        result = subprocess.run(['node', str(script), '--live-evidence'], capture_output=True, text=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('reject skipped tests', result.stderr)

    def test_missing_live_evidence_is_not_a_pass(self):
        script = Path(__file__).resolve().parents[1] / 'scenarios' / 'bot-files-ui.mjs'
        with tempfile.TemporaryDirectory() as directory:
            result = subprocess.run(['node', str(script), '--live-evidence', '--require-all-live-tests', '--docker-evidence', directory + '/missing.json'], capture_output=True, text=True)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('ENOENT', result.stderr)


class SaveFirstLiveEvidenceGateTests(unittest.TestCase):
    """Receipt failures must stop before launching a browser or generating fixtures."""
    def invoke(self, receipt, require=True):
        root = Path(__file__).resolve().parents[2]
        with tempfile.TemporaryDirectory() as directory:
            evidence = Path(directory) / 'docker.json'
            evidence.write_text(json.dumps(receipt))
            command = ['node', str(root / 'tests/scenarios/bot-files-ui.mjs'), '--live-evidence', '--docker-evidence', str(evidence)]
            if require:
                command.append('--require-all-live-tests')
            return subprocess.run(command, cwd=root, capture_output=True, text=True, timeout=15)

    def test_missing_required_live_flag_rejected(self):
        result = self.invoke({}, require=False)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('Live acceptance must reject skipped tests', result.stderr)

    def test_stale_receipt_rejected(self):
        result = self.invoke({'test': 'TestBotChatNavigateScreenshotDockerAcceptance', 'at': '2000-01-01T00:00:00Z'})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('Stale live evidence', result.stderr)

    def test_current_wrong_source_receipt_rejected(self):
        import datetime
        result = self.invoke({'test': 'TestBotChatNavigateScreenshotDockerAcceptance', 'at': datetime.datetime.now(datetime.timezone.utc).isoformat(), 'source_sha256': 'stale'})
        self.assertNotEqual(result.returncode, 0)
        self.assertIn('Evidence source changed', result.stderr)
