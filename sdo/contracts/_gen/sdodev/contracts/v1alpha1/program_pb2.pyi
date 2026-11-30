import datetime

from buf.validate import validate_pb2 as _validate_pb2
from google.protobuf import duration_pb2 as _duration_pb2
from google.protobuf import struct_pb2 as _struct_pb2
from google.protobuf import timestamp_pb2 as _timestamp_pb2
from sdodev.contracts.v1alpha1 import common_pb2 as _common_pb2
from google.protobuf.internal import containers as _containers
from google.protobuf.internal import enum_type_wrapper as _enum_type_wrapper
from google.protobuf import descriptor as _descriptor
from google.protobuf import message as _message
from collections.abc import Iterable as _Iterable, Mapping as _Mapping
from typing import ClassVar as _ClassVar, Optional as _Optional, Union as _Union

DESCRIPTOR: _descriptor.FileDescriptor

class SettlementRejectionReason(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
    __slots__ = ()
    SETTLEMENT_REJECTION_REASON_UNSPECIFIED: _ClassVar[SettlementRejectionReason]
    SETTLEMENT_REJECTION_REASON_DEPENDENCY_UNAVAILABLE: _ClassVar[SettlementRejectionReason]
    SETTLEMENT_REJECTION_REASON_SNAPSHOT_UNAVAILABLE: _ClassVar[SettlementRejectionReason]
    SETTLEMENT_REJECTION_REASON_NOT_APPLIED: _ClassVar[SettlementRejectionReason]
    SETTLEMENT_REJECTION_REASON_DRY_RUN: _ClassVar[SettlementRejectionReason]
    SETTLEMENT_REJECTION_REASON_ROLLED_BACK: _ClassVar[SettlementRejectionReason]
    SETTLEMENT_REJECTION_REASON_INCOMPLETE_EXECUTION: _ClassVar[SettlementRejectionReason]
    SETTLEMENT_REJECTION_REASON_SUPERSEDED: _ClassVar[SettlementRejectionReason]
    SETTLEMENT_REJECTION_REASON_HISTORY_UNKNOWN: _ClassVar[SettlementRejectionReason]
    SETTLEMENT_REJECTION_REASON_EXECUTION_FAILED: _ClassVar[SettlementRejectionReason]
    SETTLEMENT_REJECTION_REASON_REVISION_MISMATCH: _ClassVar[SettlementRejectionReason]
    SETTLEMENT_REJECTION_REASON_DIAGNOSER_UNAVAILABLE: _ClassVar[SettlementRejectionReason]
    SETTLEMENT_REJECTION_REASON_WRITE_SCOPE_UNKNOWN: _ClassVar[SettlementRejectionReason]
    SETTLEMENT_REJECTION_REASON_ROLLOUT_PENDING: _ClassVar[SettlementRejectionReason]
    SETTLEMENT_REJECTION_REASON_ROLLOUT_FAILED: _ClassVar[SettlementRejectionReason]
    SETTLEMENT_REJECTION_REASON_SOURCE_RESIDUAL: _ClassVar[SettlementRejectionReason]
    SETTLEMENT_REJECTION_REASON_DIAGNOSIS_NOT_CLEAR: _ClassVar[SettlementRejectionReason]
    SETTLEMENT_REJECTION_REASON_HEALTH_NOT_CLEAR: _ClassVar[SettlementRejectionReason]
    SETTLEMENT_REJECTION_REASON_EFFECT_NOT_CONFIRMED: _ClassVar[SettlementRejectionReason]
    SETTLEMENT_REJECTION_REASON_BINDING_INCOMPLETE: _ClassVar[SettlementRejectionReason]
SETTLEMENT_REJECTION_REASON_UNSPECIFIED: SettlementRejectionReason
SETTLEMENT_REJECTION_REASON_DEPENDENCY_UNAVAILABLE: SettlementRejectionReason
SETTLEMENT_REJECTION_REASON_SNAPSHOT_UNAVAILABLE: SettlementRejectionReason
SETTLEMENT_REJECTION_REASON_NOT_APPLIED: SettlementRejectionReason
SETTLEMENT_REJECTION_REASON_DRY_RUN: SettlementRejectionReason
SETTLEMENT_REJECTION_REASON_ROLLED_BACK: SettlementRejectionReason
SETTLEMENT_REJECTION_REASON_INCOMPLETE_EXECUTION: SettlementRejectionReason
SETTLEMENT_REJECTION_REASON_SUPERSEDED: SettlementRejectionReason
SETTLEMENT_REJECTION_REASON_HISTORY_UNKNOWN: SettlementRejectionReason
SETTLEMENT_REJECTION_REASON_EXECUTION_FAILED: SettlementRejectionReason
SETTLEMENT_REJECTION_REASON_REVISION_MISMATCH: SettlementRejectionReason
SETTLEMENT_REJECTION_REASON_DIAGNOSER_UNAVAILABLE: SettlementRejectionReason
SETTLEMENT_REJECTION_REASON_WRITE_SCOPE_UNKNOWN: SettlementRejectionReason
SETTLEMENT_REJECTION_REASON_ROLLOUT_PENDING: SettlementRejectionReason
SETTLEMENT_REJECTION_REASON_ROLLOUT_FAILED: SettlementRejectionReason
SETTLEMENT_REJECTION_REASON_SOURCE_RESIDUAL: SettlementRejectionReason
SETTLEMENT_REJECTION_REASON_DIAGNOSIS_NOT_CLEAR: SettlementRejectionReason
SETTLEMENT_REJECTION_REASON_HEALTH_NOT_CLEAR: SettlementRejectionReason
SETTLEMENT_REJECTION_REASON_EFFECT_NOT_CONFIRMED: SettlementRejectionReason
SETTLEMENT_REJECTION_REASON_BINDING_INCOMPLETE: SettlementRejectionReason

class ProgramSpec(_message.Message):
    __slots__ = ("id", "params")
    ID_FIELD_NUMBER: _ClassVar[int]
    PARAMS_FIELD_NUMBER: _ClassVar[int]
    id: str
    params: _containers.RepeatedCompositeFieldContainer[ParamSpec]
    def __init__(self, id: _Optional[str] = ..., params: _Optional[_Iterable[_Union[ParamSpec, _Mapping]]] = ...) -> None: ...

class ParamSpec(_message.Message):
    __slots__ = ("name", "kind", "required", "value_kind", "default")
    NAME_FIELD_NUMBER: _ClassVar[int]
    KIND_FIELD_NUMBER: _ClassVar[int]
    REQUIRED_FIELD_NUMBER: _ClassVar[int]
    VALUE_KIND_FIELD_NUMBER: _ClassVar[int]
    DEFAULT_FIELD_NUMBER: _ClassVar[int]
    name: str
    kind: str
    required: bool
    value_kind: str
    default: _struct_pb2.Value
    def __init__(self, name: _Optional[str] = ..., kind: _Optional[str] = ..., required: _Optional[bool] = ..., value_kind: _Optional[str] = ..., default: _Optional[_Union[_struct_pb2.Value, _Mapping]] = ...) -> None: ...

class Binding(_message.Message):
    __slots__ = ("name", "object", "value")
    NAME_FIELD_NUMBER: _ClassVar[int]
    OBJECT_FIELD_NUMBER: _ClassVar[int]
    VALUE_FIELD_NUMBER: _ClassVar[int]
    name: str
    object: _common_pb2.ObjectRef
    value: _struct_pb2.Value
    def __init__(self, name: _Optional[str] = ..., object: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., value: _Optional[_Union[_struct_pb2.Value, _Mapping]] = ...) -> None: ...

class Verdict(_message.Message):
    __slots__ = ("result", "evidence", "question", "cause_class", "reach")
    class Result(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
        __slots__ = ()
        RESULT_UNSPECIFIED: _ClassVar[Verdict.Result]
        RESULT_MATCH: _ClassVar[Verdict.Result]
        RESULT_NO_MATCH: _ClassVar[Verdict.Result]
        RESULT_UNKNOWN: _ClassVar[Verdict.Result]
        RESULT_NEEDS_JUDGEMENT: _ClassVar[Verdict.Result]
    RESULT_UNSPECIFIED: Verdict.Result
    RESULT_MATCH: Verdict.Result
    RESULT_NO_MATCH: Verdict.Result
    RESULT_UNKNOWN: Verdict.Result
    RESULT_NEEDS_JUDGEMENT: Verdict.Result
    RESULT_FIELD_NUMBER: _ClassVar[int]
    EVIDENCE_FIELD_NUMBER: _ClassVar[int]
    QUESTION_FIELD_NUMBER: _ClassVar[int]
    CAUSE_CLASS_FIELD_NUMBER: _ClassVar[int]
    REACH_FIELD_NUMBER: _ClassVar[int]
    result: Verdict.Result
    evidence: _containers.RepeatedCompositeFieldContainer[Evidence]
    question: str
    cause_class: str
    reach: str
    def __init__(self, result: _Optional[_Union[Verdict.Result, str]] = ..., evidence: _Optional[_Iterable[_Union[Evidence, _Mapping]]] = ..., question: _Optional[str] = ..., cause_class: _Optional[str] = ..., reach: _Optional[str] = ...) -> None: ...

class Evidence(_message.Message):
    __slots__ = ("resource", "fact", "observed", "expected")
    RESOURCE_FIELD_NUMBER: _ClassVar[int]
    FACT_FIELD_NUMBER: _ClassVar[int]
    OBSERVED_FIELD_NUMBER: _ClassVar[int]
    EXPECTED_FIELD_NUMBER: _ClassVar[int]
    resource: _common_pb2.ObjectRef
    fact: str
    observed: str
    expected: str
    def __init__(self, resource: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., fact: _Optional[str] = ..., observed: _Optional[str] = ..., expected: _Optional[str] = ...) -> None: ...

class Plan(_message.Message):
    __slots__ = ("actions", "rationale")
    ACTIONS_FIELD_NUMBER: _ClassVar[int]
    RATIONALE_FIELD_NUMBER: _ClassVar[int]
    actions: _containers.RepeatedCompositeFieldContainer[Action]
    rationale: str
    def __init__(self, actions: _Optional[_Iterable[_Union[Action, _Mapping]]] = ..., rationale: _Optional[str] = ...) -> None: ...

class Action(_message.Message):
    __slots__ = ("reconcile_from_source", "rollback", "set_field", "restart_rollout", "create_from_source", "delete_object", "delete_pod", "scale_workload", "exec", "remove_service_port", "ensure_database_user", "patch_object", "apply_object", "kubernetes_request", "wait_for", "ensure_exec", "ensure_http", "run_job", "run_script", "sync_webhook_ca", "retire_old_revision", "retry_admission", "store_backup", "invalidate_derived", "repair_data", "restore_backup", "restore_store_item", "check_store_credential", "escalate", "propose_source_change", "unencodable")
    RECONCILE_FROM_SOURCE_FIELD_NUMBER: _ClassVar[int]
    ROLLBACK_FIELD_NUMBER: _ClassVar[int]
    SET_FIELD_FIELD_NUMBER: _ClassVar[int]
    RESTART_ROLLOUT_FIELD_NUMBER: _ClassVar[int]
    CREATE_FROM_SOURCE_FIELD_NUMBER: _ClassVar[int]
    DELETE_OBJECT_FIELD_NUMBER: _ClassVar[int]
    DELETE_POD_FIELD_NUMBER: _ClassVar[int]
    SCALE_WORKLOAD_FIELD_NUMBER: _ClassVar[int]
    EXEC_FIELD_NUMBER: _ClassVar[int]
    REMOVE_SERVICE_PORT_FIELD_NUMBER: _ClassVar[int]
    ENSURE_DATABASE_USER_FIELD_NUMBER: _ClassVar[int]
    PATCH_OBJECT_FIELD_NUMBER: _ClassVar[int]
    APPLY_OBJECT_FIELD_NUMBER: _ClassVar[int]
    KUBERNETES_REQUEST_FIELD_NUMBER: _ClassVar[int]
    WAIT_FOR_FIELD_NUMBER: _ClassVar[int]
    ENSURE_EXEC_FIELD_NUMBER: _ClassVar[int]
    ENSURE_HTTP_FIELD_NUMBER: _ClassVar[int]
    RUN_JOB_FIELD_NUMBER: _ClassVar[int]
    RUN_SCRIPT_FIELD_NUMBER: _ClassVar[int]
    SYNC_WEBHOOK_CA_FIELD_NUMBER: _ClassVar[int]
    RETIRE_OLD_REVISION_FIELD_NUMBER: _ClassVar[int]
    RETRY_ADMISSION_FIELD_NUMBER: _ClassVar[int]
    STORE_BACKUP_FIELD_NUMBER: _ClassVar[int]
    INVALIDATE_DERIVED_FIELD_NUMBER: _ClassVar[int]
    REPAIR_DATA_FIELD_NUMBER: _ClassVar[int]
    RESTORE_BACKUP_FIELD_NUMBER: _ClassVar[int]
    RESTORE_STORE_ITEM_FIELD_NUMBER: _ClassVar[int]
    CHECK_STORE_CREDENTIAL_FIELD_NUMBER: _ClassVar[int]
    ESCALATE_FIELD_NUMBER: _ClassVar[int]
    PROPOSE_SOURCE_CHANGE_FIELD_NUMBER: _ClassVar[int]
    UNENCODABLE_FIELD_NUMBER: _ClassVar[int]
    reconcile_from_source: ReconcileFromSource
    rollback: Rollback
    set_field: SetField
    restart_rollout: RestartRollout
    create_from_source: CreateFromSource
    delete_object: DeleteObject
    delete_pod: DeletePod
    scale_workload: ScaleWorkload
    exec: Exec
    remove_service_port: RemoveServicePort
    ensure_database_user: EnsureDatabaseUser
    patch_object: PatchObject
    apply_object: ApplyObject
    kubernetes_request: KubernetesRequest
    wait_for: WaitFor
    ensure_exec: EnsureExec
    ensure_http: EnsureHttp
    run_job: RunJob
    run_script: RunScript
    sync_webhook_ca: SyncWebhookCA
    retire_old_revision: RetireOldRevision
    retry_admission: RetryAdmission
    store_backup: StoreBackup
    invalidate_derived: InvalidateDerived
    repair_data: RepairData
    restore_backup: RestoreBackup
    restore_store_item: RestoreStoreItem
    check_store_credential: CheckStoreCredential
    escalate: Escalate
    propose_source_change: ProposeSourceChange
    unencodable: UnencodableAction
    def __init__(self, reconcile_from_source: _Optional[_Union[ReconcileFromSource, _Mapping]] = ..., rollback: _Optional[_Union[Rollback, _Mapping]] = ..., set_field: _Optional[_Union[SetField, _Mapping]] = ..., restart_rollout: _Optional[_Union[RestartRollout, _Mapping]] = ..., create_from_source: _Optional[_Union[CreateFromSource, _Mapping]] = ..., delete_object: _Optional[_Union[DeleteObject, _Mapping]] = ..., delete_pod: _Optional[_Union[DeletePod, _Mapping]] = ..., scale_workload: _Optional[_Union[ScaleWorkload, _Mapping]] = ..., exec: _Optional[_Union[Exec, _Mapping]] = ..., remove_service_port: _Optional[_Union[RemoveServicePort, _Mapping]] = ..., ensure_database_user: _Optional[_Union[EnsureDatabaseUser, _Mapping]] = ..., patch_object: _Optional[_Union[PatchObject, _Mapping]] = ..., apply_object: _Optional[_Union[ApplyObject, _Mapping]] = ..., kubernetes_request: _Optional[_Union[KubernetesRequest, _Mapping]] = ..., wait_for: _Optional[_Union[WaitFor, _Mapping]] = ..., ensure_exec: _Optional[_Union[EnsureExec, _Mapping]] = ..., ensure_http: _Optional[_Union[EnsureHttp, _Mapping]] = ..., run_job: _Optional[_Union[RunJob, _Mapping]] = ..., run_script: _Optional[_Union[RunScript, _Mapping]] = ..., sync_webhook_ca: _Optional[_Union[SyncWebhookCA, _Mapping]] = ..., retire_old_revision: _Optional[_Union[RetireOldRevision, _Mapping]] = ..., retry_admission: _Optional[_Union[RetryAdmission, _Mapping]] = ..., store_backup: _Optional[_Union[StoreBackup, _Mapping]] = ..., invalidate_derived: _Optional[_Union[InvalidateDerived, _Mapping]] = ..., repair_data: _Optional[_Union[RepairData, _Mapping]] = ..., restore_backup: _Optional[_Union[RestoreBackup, _Mapping]] = ..., restore_store_item: _Optional[_Union[RestoreStoreItem, _Mapping]] = ..., check_store_credential: _Optional[_Union[CheckStoreCredential, _Mapping]] = ..., escalate: _Optional[_Union[Escalate, _Mapping]] = ..., propose_source_change: _Optional[_Union[ProposeSourceChange, _Mapping]] = ..., unencodable: _Optional[_Union[UnencodableAction, _Mapping]] = ...) -> None: ...

class Escalate(_message.Message):
    __slots__ = ("reason", "resources")
    REASON_FIELD_NUMBER: _ClassVar[int]
    RESOURCES_FIELD_NUMBER: _ClassVar[int]
    reason: str
    resources: _containers.RepeatedCompositeFieldContainer[_common_pb2.ObjectRef]
    def __init__(self, reason: _Optional[str] = ..., resources: _Optional[_Iterable[_Union[_common_pb2.ObjectRef, _Mapping]]] = ...) -> None: ...

class ProposeSourceChange(_message.Message):
    __slots__ = ("ref", "path", "value", "reason")
    REF_FIELD_NUMBER: _ClassVar[int]
    PATH_FIELD_NUMBER: _ClassVar[int]
    VALUE_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    ref: _common_pb2.ObjectRef
    path: str
    value: PlanValue
    reason: str
    def __init__(self, ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., path: _Optional[str] = ..., value: _Optional[_Union[PlanValue, _Mapping]] = ..., reason: _Optional[str] = ...) -> None: ...

class CreateFromSource(_message.Message):
    __slots__ = ("ref", "reason")
    REF_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    ref: _common_pb2.ObjectRef
    reason: str
    def __init__(self, ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., reason: _Optional[str] = ...) -> None: ...

class DeleteObject(_message.Message):
    __slots__ = ("ref", "reason")
    REF_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    ref: _common_pb2.ObjectRef
    reason: str
    def __init__(self, ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., reason: _Optional[str] = ...) -> None: ...

class PlanObjectEffect(_message.Message):
    __slots__ = ("operation", "ref", "uid", "state", "confirmed", "irreversible", "deleted_pre_image", "reason")
    OPERATION_FIELD_NUMBER: _ClassVar[int]
    REF_FIELD_NUMBER: _ClassVar[int]
    UID_FIELD_NUMBER: _ClassVar[int]
    STATE_FIELD_NUMBER: _ClassVar[int]
    CONFIRMED_FIELD_NUMBER: _ClassVar[int]
    IRREVERSIBLE_FIELD_NUMBER: _ClassVar[int]
    DELETED_PRE_IMAGE_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    operation: str
    ref: _common_pb2.ObjectRef
    uid: str
    state: str
    confirmed: bool
    irreversible: bool
    deleted_pre_image: _struct_pb2.Struct
    reason: str
    def __init__(self, operation: _Optional[str] = ..., ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., uid: _Optional[str] = ..., state: _Optional[str] = ..., confirmed: _Optional[bool] = ..., irreversible: _Optional[bool] = ..., deleted_pre_image: _Optional[_Union[_struct_pb2.Struct, _Mapping]] = ..., reason: _Optional[str] = ...) -> None: ...

class ReconcileFromSource(_message.Message):
    __slots__ = ("ref",)
    REF_FIELD_NUMBER: _ClassVar[int]
    ref: _common_pb2.ObjectRef
    def __init__(self, ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ...) -> None: ...

class Rollback(_message.Message):
    __slots__ = ("ref", "to_revision")
    REF_FIELD_NUMBER: _ClassVar[int]
    TO_REVISION_FIELD_NUMBER: _ClassVar[int]
    ref: _common_pb2.ObjectRef
    to_revision: str
    def __init__(self, ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., to_revision: _Optional[str] = ...) -> None: ...

class SetField(_message.Message):
    __slots__ = ("ref", "path", "value", "reason", "document_format", "document_path")
    REF_FIELD_NUMBER: _ClassVar[int]
    PATH_FIELD_NUMBER: _ClassVar[int]
    VALUE_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    DOCUMENT_FORMAT_FIELD_NUMBER: _ClassVar[int]
    DOCUMENT_PATH_FIELD_NUMBER: _ClassVar[int]
    ref: _common_pb2.ObjectRef
    path: str
    value: PlanValue
    reason: str
    document_format: str
    document_path: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., path: _Optional[str] = ..., value: _Optional[_Union[PlanValue, _Mapping]] = ..., reason: _Optional[str] = ..., document_format: _Optional[str] = ..., document_path: _Optional[_Iterable[str]] = ...) -> None: ...

class PlanValue(_message.Message):
    __slots__ = ("source", "observed", "parameter")
    SOURCE_FIELD_NUMBER: _ClassVar[int]
    OBSERVED_FIELD_NUMBER: _ClassVar[int]
    PARAMETER_FIELD_NUMBER: _ClassVar[int]
    source: ValueField
    observed: ValueField
    parameter: str
    def __init__(self, source: _Optional[_Union[ValueField, _Mapping]] = ..., observed: _Optional[_Union[ValueField, _Mapping]] = ..., parameter: _Optional[str] = ...) -> None: ...

class ValueField(_message.Message):
    __slots__ = ("ref", "path")
    REF_FIELD_NUMBER: _ClassVar[int]
    PATH_FIELD_NUMBER: _ClassVar[int]
    ref: _common_pb2.ObjectRef
    path: str
    def __init__(self, ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., path: _Optional[str] = ...) -> None: ...

class ValueProvenance(_message.Message):
    __slots__ = ("origin", "ref", "path", "source_commit", "resource_version", "parameter")
    ORIGIN_FIELD_NUMBER: _ClassVar[int]
    REF_FIELD_NUMBER: _ClassVar[int]
    PATH_FIELD_NUMBER: _ClassVar[int]
    SOURCE_COMMIT_FIELD_NUMBER: _ClassVar[int]
    RESOURCE_VERSION_FIELD_NUMBER: _ClassVar[int]
    PARAMETER_FIELD_NUMBER: _ClassVar[int]
    origin: str
    ref: _common_pb2.ObjectRef
    path: str
    source_commit: str
    resource_version: str
    parameter: str
    def __init__(self, origin: _Optional[str] = ..., ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., path: _Optional[str] = ..., source_commit: _Optional[str] = ..., resource_version: _Optional[str] = ..., parameter: _Optional[str] = ...) -> None: ...

class ActionReport(_message.Message):
    __slots__ = ("webhook_ca_digest", "action_index", "status", "values", "exit_code", "external_effect_json", "kubernetes_effect_json", "recording_error", "job_status_json", "script_result_json", "source_reconcile", "source_change_json", "failure_reason")
    WEBHOOK_CA_DIGEST_FIELD_NUMBER: _ClassVar[int]
    ACTION_INDEX_FIELD_NUMBER: _ClassVar[int]
    STATUS_FIELD_NUMBER: _ClassVar[int]
    VALUES_FIELD_NUMBER: _ClassVar[int]
    EXIT_CODE_FIELD_NUMBER: _ClassVar[int]
    EXTERNAL_EFFECT_JSON_FIELD_NUMBER: _ClassVar[int]
    KUBERNETES_EFFECT_JSON_FIELD_NUMBER: _ClassVar[int]
    RECORDING_ERROR_FIELD_NUMBER: _ClassVar[int]
    JOB_STATUS_JSON_FIELD_NUMBER: _ClassVar[int]
    SCRIPT_RESULT_JSON_FIELD_NUMBER: _ClassVar[int]
    SOURCE_RECONCILE_FIELD_NUMBER: _ClassVar[int]
    SOURCE_CHANGE_JSON_FIELD_NUMBER: _ClassVar[int]
    FAILURE_REASON_FIELD_NUMBER: _ClassVar[int]
    webhook_ca_digest: str
    action_index: int
    status: str
    values: _containers.RepeatedCompositeFieldContainer[ValueProvenance]
    exit_code: int
    external_effect_json: bytes
    kubernetes_effect_json: bytes
    recording_error: str
    job_status_json: bytes
    script_result_json: bytes
    source_reconcile: SourceReconcileResult
    source_change_json: bytes
    failure_reason: str
    def __init__(self, webhook_ca_digest: _Optional[str] = ..., action_index: _Optional[int] = ..., status: _Optional[str] = ..., values: _Optional[_Iterable[_Union[ValueProvenance, _Mapping]]] = ..., exit_code: _Optional[int] = ..., external_effect_json: _Optional[bytes] = ..., kubernetes_effect_json: _Optional[bytes] = ..., recording_error: _Optional[str] = ..., job_status_json: _Optional[bytes] = ..., script_result_json: _Optional[bytes] = ..., source_reconcile: _Optional[_Union[SourceReconcileResult, _Mapping]] = ..., source_change_json: _Optional[bytes] = ..., failure_reason: _Optional[str] = ...) -> None: ...

class SourceReconcileResult(_message.Message):
    __slots__ = ("ref", "converged", "residual_paths", "observation_error", "additions_known", "rollout_steps")
    REF_FIELD_NUMBER: _ClassVar[int]
    CONVERGED_FIELD_NUMBER: _ClassVar[int]
    RESIDUAL_PATHS_FIELD_NUMBER: _ClassVar[int]
    OBSERVATION_ERROR_FIELD_NUMBER: _ClassVar[int]
    ADDITIONS_KNOWN_FIELD_NUMBER: _ClassVar[int]
    ROLLOUT_STEPS_FIELD_NUMBER: _ClassVar[int]
    ref: _common_pb2.ObjectRef
    converged: bool
    residual_paths: _containers.RepeatedScalarFieldContainer[str]
    observation_error: str
    additions_known: bool
    rollout_steps: _containers.RepeatedCompositeFieldContainer[SourceRolloutStep]
    def __init__(self, ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., converged: _Optional[bool] = ..., residual_paths: _Optional[_Iterable[str]] = ..., observation_error: _Optional[str] = ..., additions_known: _Optional[bool] = ..., rollout_steps: _Optional[_Iterable[_Union[SourceRolloutStep, _Mapping]]] = ...) -> None: ...

class SourceRolloutStep(_message.Message):
    __slots__ = ("workload", "ref", "status", "error")
    WORKLOAD_FIELD_NUMBER: _ClassVar[int]
    REF_FIELD_NUMBER: _ClassVar[int]
    STATUS_FIELD_NUMBER: _ClassVar[int]
    ERROR_FIELD_NUMBER: _ClassVar[int]
    workload: _common_pb2.ObjectRef
    ref: _common_pb2.ObjectRef
    status: str
    error: str
    def __init__(self, workload: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., status: _Optional[str] = ..., error: _Optional[str] = ...) -> None: ...

class DeletePod(_message.Message):
    __slots__ = ("ref",)
    REF_FIELD_NUMBER: _ClassVar[int]
    ref: _common_pb2.ObjectRef
    def __init__(self, ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ...) -> None: ...

class ScaleWorkload(_message.Message):
    __slots__ = ("ref", "replicas")
    REF_FIELD_NUMBER: _ClassVar[int]
    REPLICAS_FIELD_NUMBER: _ClassVar[int]
    ref: _common_pb2.ObjectRef
    replicas: PlanValue
    def __init__(self, ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., replicas: _Optional[_Union[PlanValue, _Mapping]] = ...) -> None: ...

class RetryAdmission(_message.Message):
    __slots__ = ("ref",)
    REF_FIELD_NUMBER: _ClassVar[int]
    ref: _common_pb2.ObjectRef
    def __init__(self, ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ...) -> None: ...

class RetireOldRevision(_message.Message):
    __slots__ = ("ref",)
    REF_FIELD_NUMBER: _ClassVar[int]
    ref: _common_pb2.ObjectRef
    def __init__(self, ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ...) -> None: ...

class Exec(_message.Message):
    __slots__ = ("pod", "container", "command")
    POD_FIELD_NUMBER: _ClassVar[int]
    CONTAINER_FIELD_NUMBER: _ClassVar[int]
    COMMAND_FIELD_NUMBER: _ClassVar[int]
    pod: _common_pb2.ObjectRef
    container: str
    command: _containers.RepeatedCompositeFieldContainer[PlanValue]
    def __init__(self, pod: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., container: _Optional[str] = ..., command: _Optional[_Iterable[_Union[PlanValue, _Mapping]]] = ...) -> None: ...

class RestartRollout(_message.Message):
    __slots__ = ("ref", "reason")
    REF_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    ref: _common_pb2.ObjectRef
    reason: str
    def __init__(self, ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., reason: _Optional[str] = ...) -> None: ...

class ProgramRun(_message.Message):
    __slots__ = ("program_id", "bindings", "verdict", "duration", "error", "finding_fingerprint", "program_revision", "binding_source", "can_mitigate", "read_trace", "retrieval")
    PROGRAM_ID_FIELD_NUMBER: _ClassVar[int]
    BINDINGS_FIELD_NUMBER: _ClassVar[int]
    VERDICT_FIELD_NUMBER: _ClassVar[int]
    DURATION_FIELD_NUMBER: _ClassVar[int]
    ERROR_FIELD_NUMBER: _ClassVar[int]
    FINDING_FINGERPRINT_FIELD_NUMBER: _ClassVar[int]
    PROGRAM_REVISION_FIELD_NUMBER: _ClassVar[int]
    BINDING_SOURCE_FIELD_NUMBER: _ClassVar[int]
    CAN_MITIGATE_FIELD_NUMBER: _ClassVar[int]
    READ_TRACE_FIELD_NUMBER: _ClassVar[int]
    RETRIEVAL_FIELD_NUMBER: _ClassVar[int]
    program_id: str
    bindings: _containers.RepeatedCompositeFieldContainer[Binding]
    verdict: Verdict
    duration: _duration_pb2.Duration
    error: str
    finding_fingerprint: str
    program_revision: str
    binding_source: str
    can_mitigate: bool
    read_trace: _containers.RepeatedCompositeFieldContainer[ReadStep]
    retrieval: str
    def __init__(self, program_id: _Optional[str] = ..., bindings: _Optional[_Iterable[_Union[Binding, _Mapping]]] = ..., verdict: _Optional[_Union[Verdict, _Mapping]] = ..., duration: _Optional[_Union[datetime.timedelta, _duration_pb2.Duration, _Mapping]] = ..., error: _Optional[str] = ..., finding_fingerprint: _Optional[str] = ..., program_revision: _Optional[str] = ..., binding_source: _Optional[str] = ..., can_mitigate: _Optional[bool] = ..., read_trace: _Optional[_Iterable[_Union[ReadStep, _Mapping]]] = ..., retrieval: _Optional[str] = ...) -> None: ...

class PlaybookVerdict(_message.Message):
    __slots__ = ("playbook_id", "program_revision", "result", "reason", "retrieval", "unknown_on_recurrence", "asked_at")
    PLAYBOOK_ID_FIELD_NUMBER: _ClassVar[int]
    PROGRAM_REVISION_FIELD_NUMBER: _ClassVar[int]
    RESULT_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    RETRIEVAL_FIELD_NUMBER: _ClassVar[int]
    UNKNOWN_ON_RECURRENCE_FIELD_NUMBER: _ClassVar[int]
    ASKED_AT_FIELD_NUMBER: _ClassVar[int]
    playbook_id: str
    program_revision: str
    result: str
    reason: str
    retrieval: str
    unknown_on_recurrence: int
    asked_at: _timestamp_pb2.Timestamp
    def __init__(self, playbook_id: _Optional[str] = ..., program_revision: _Optional[str] = ..., result: _Optional[str] = ..., reason: _Optional[str] = ..., retrieval: _Optional[str] = ..., unknown_on_recurrence: _Optional[int] = ..., asked_at: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ...) -> None: ...

class ReadStep(_message.Message):
    __slots__ = ("op", "target", "outcome")
    OP_FIELD_NUMBER: _ClassVar[int]
    TARGET_FIELD_NUMBER: _ClassVar[int]
    OUTCOME_FIELD_NUMBER: _ClassVar[int]
    op: str
    target: str
    outcome: str
    def __init__(self, op: _Optional[str] = ..., target: _Optional[str] = ..., outcome: _Optional[str] = ...) -> None: ...

class RolloutPending(_message.Message):
    __slots__ = ("reason_code", "admission_configurations", "admission_webhooks", "reason", "blockers")
    REASON_CODE_FIELD_NUMBER: _ClassVar[int]
    ADMISSION_CONFIGURATIONS_FIELD_NUMBER: _ClassVar[int]
    ADMISSION_WEBHOOKS_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    BLOCKERS_FIELD_NUMBER: _ClassVar[int]
    reason_code: str
    admission_configurations: _containers.RepeatedCompositeFieldContainer[_common_pb2.ObjectRef]
    admission_webhooks: _containers.RepeatedScalarFieldContainer[str]
    reason: str
    blockers: _containers.RepeatedCompositeFieldContainer[RolloutBlocker]
    def __init__(self, reason_code: _Optional[str] = ..., admission_configurations: _Optional[_Iterable[_Union[_common_pb2.ObjectRef, _Mapping]]] = ..., admission_webhooks: _Optional[_Iterable[str]] = ..., reason: _Optional[str] = ..., blockers: _Optional[_Iterable[_Union[RolloutBlocker, _Mapping]]] = ...) -> None: ...

class RolloutBlocker(_message.Message):
    __slots__ = ("ref", "reason", "warning_events", "release")
    REF_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    WARNING_EVENTS_FIELD_NUMBER: _ClassVar[int]
    RELEASE_FIELD_NUMBER: _ClassVar[int]
    ref: _common_pb2.ObjectRef
    reason: str
    warning_events: _containers.RepeatedScalarFieldContainer[str]
    release: _containers.RepeatedCompositeFieldContainer[Action]
    def __init__(self, ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., reason: _Optional[str] = ..., warning_events: _Optional[_Iterable[str]] = ..., release: _Optional[_Iterable[_Union[Action, _Mapping]]] = ...) -> None: ...

class RecoveryWait(_message.Message):
    __slots__ = ("exit_reason", "duration")
    class ExitReason(int, metaclass=_enum_type_wrapper.EnumTypeWrapper):
        __slots__ = ()
        EXIT_REASON_UNSPECIFIED: _ClassVar[RecoveryWait.ExitReason]
        EXIT_REASON_CLEARED: _ClassVar[RecoveryWait.ExitReason]
        EXIT_REASON_DEADLINE: _ClassVar[RecoveryWait.ExitReason]
        EXIT_REASON_BLOCKER: _ClassVar[RecoveryWait.ExitReason]
        EXIT_REASON_FAILED: _ClassVar[RecoveryWait.ExitReason]
        EXIT_REASON_UNCOVERED: _ClassVar[RecoveryWait.ExitReason]
        EXIT_REASON_NOTHING_APPLIED: _ClassVar[RecoveryWait.ExitReason]
        EXIT_REASON_BUILTIN_ONLY: _ClassVar[RecoveryWait.ExitReason]
        EXIT_REASON_REPAIRED: _ClassVar[RecoveryWait.ExitReason]
    EXIT_REASON_UNSPECIFIED: RecoveryWait.ExitReason
    EXIT_REASON_CLEARED: RecoveryWait.ExitReason
    EXIT_REASON_DEADLINE: RecoveryWait.ExitReason
    EXIT_REASON_BLOCKER: RecoveryWait.ExitReason
    EXIT_REASON_FAILED: RecoveryWait.ExitReason
    EXIT_REASON_UNCOVERED: RecoveryWait.ExitReason
    EXIT_REASON_NOTHING_APPLIED: RecoveryWait.ExitReason
    EXIT_REASON_BUILTIN_ONLY: RecoveryWait.ExitReason
    EXIT_REASON_REPAIRED: RecoveryWait.ExitReason
    EXIT_REASON_FIELD_NUMBER: _ClassVar[int]
    DURATION_FIELD_NUMBER: _ClassVar[int]
    exit_reason: RecoveryWait.ExitReason
    duration: _duration_pb2.Duration
    def __init__(self, exit_reason: _Optional[_Union[RecoveryWait.ExitReason, str]] = ..., duration: _Optional[_Union[datetime.timedelta, _duration_pb2.Duration, _Mapping]] = ...) -> None: ...

class PlanApplication(_message.Message):
    __slots__ = ("plan", "applied", "dry_run", "verification", "application_id", "program_ids", "error", "duration", "rolled_back", "rollback_error", "actions_applied", "started_at", "completed_at", "verification_completed", "verification_passed", "final_equivalence_verified", "object_effects", "action_reports", "rollout_pending", "recovery_wait", "final_verification_basis", "settlement_rejection_reason", "running_commit", "running_dirty", "effect_confirmation")
    PLAN_FIELD_NUMBER: _ClassVar[int]
    APPLIED_FIELD_NUMBER: _ClassVar[int]
    DRY_RUN_FIELD_NUMBER: _ClassVar[int]
    VERIFICATION_FIELD_NUMBER: _ClassVar[int]
    APPLICATION_ID_FIELD_NUMBER: _ClassVar[int]
    PROGRAM_IDS_FIELD_NUMBER: _ClassVar[int]
    ERROR_FIELD_NUMBER: _ClassVar[int]
    DURATION_FIELD_NUMBER: _ClassVar[int]
    ROLLED_BACK_FIELD_NUMBER: _ClassVar[int]
    ROLLBACK_ERROR_FIELD_NUMBER: _ClassVar[int]
    ACTIONS_APPLIED_FIELD_NUMBER: _ClassVar[int]
    STARTED_AT_FIELD_NUMBER: _ClassVar[int]
    COMPLETED_AT_FIELD_NUMBER: _ClassVar[int]
    VERIFICATION_COMPLETED_FIELD_NUMBER: _ClassVar[int]
    VERIFICATION_PASSED_FIELD_NUMBER: _ClassVar[int]
    FINAL_EQUIVALENCE_VERIFIED_FIELD_NUMBER: _ClassVar[int]
    OBJECT_EFFECTS_FIELD_NUMBER: _ClassVar[int]
    ACTION_REPORTS_FIELD_NUMBER: _ClassVar[int]
    ROLLOUT_PENDING_FIELD_NUMBER: _ClassVar[int]
    RECOVERY_WAIT_FIELD_NUMBER: _ClassVar[int]
    FINAL_VERIFICATION_BASIS_FIELD_NUMBER: _ClassVar[int]
    SETTLEMENT_REJECTION_REASON_FIELD_NUMBER: _ClassVar[int]
    RUNNING_COMMIT_FIELD_NUMBER: _ClassVar[int]
    RUNNING_DIRTY_FIELD_NUMBER: _ClassVar[int]
    EFFECT_CONFIRMATION_FIELD_NUMBER: _ClassVar[int]
    plan: Plan
    applied: bool
    dry_run: bool
    verification: Verdict
    application_id: str
    program_ids: _containers.RepeatedScalarFieldContainer[str]
    error: str
    duration: _duration_pb2.Duration
    rolled_back: bool
    rollback_error: str
    actions_applied: _containers.RepeatedCompositeFieldContainer[Action]
    started_at: _timestamp_pb2.Timestamp
    completed_at: _timestamp_pb2.Timestamp
    verification_completed: bool
    verification_passed: bool
    final_equivalence_verified: bool
    object_effects: _containers.RepeatedCompositeFieldContainer[PlanObjectEffect]
    action_reports: _containers.RepeatedCompositeFieldContainer[ActionReport]
    rollout_pending: RolloutPending
    recovery_wait: RecoveryWait
    final_verification_basis: str
    settlement_rejection_reason: SettlementRejectionReason
    running_commit: str
    running_dirty: bool
    effect_confirmation: EffectConfirmation
    def __init__(self, plan: _Optional[_Union[Plan, _Mapping]] = ..., applied: _Optional[bool] = ..., dry_run: _Optional[bool] = ..., verification: _Optional[_Union[Verdict, _Mapping]] = ..., application_id: _Optional[str] = ..., program_ids: _Optional[_Iterable[str]] = ..., error: _Optional[str] = ..., duration: _Optional[_Union[datetime.timedelta, _duration_pb2.Duration, _Mapping]] = ..., rolled_back: _Optional[bool] = ..., rollback_error: _Optional[str] = ..., actions_applied: _Optional[_Iterable[_Union[Action, _Mapping]]] = ..., started_at: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., completed_at: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., verification_completed: _Optional[bool] = ..., verification_passed: _Optional[bool] = ..., final_equivalence_verified: _Optional[bool] = ..., object_effects: _Optional[_Iterable[_Union[PlanObjectEffect, _Mapping]]] = ..., action_reports: _Optional[_Iterable[_Union[ActionReport, _Mapping]]] = ..., rollout_pending: _Optional[_Union[RolloutPending, _Mapping]] = ..., recovery_wait: _Optional[_Union[RecoveryWait, _Mapping]] = ..., final_verification_basis: _Optional[str] = ..., settlement_rejection_reason: _Optional[_Union[SettlementRejectionReason, str]] = ..., running_commit: _Optional[str] = ..., running_dirty: _Optional[bool] = ..., effect_confirmation: _Optional[_Union[EffectConfirmation, _Mapping]] = ...) -> None: ...

class UnencodableAction(_message.Message):
    __slots__ = ("action_type", "ref", "reason")
    ACTION_TYPE_FIELD_NUMBER: _ClassVar[int]
    REF_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    action_type: str
    ref: _common_pb2.ObjectRef
    reason: str
    def __init__(self, action_type: _Optional[str] = ..., ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., reason: _Optional[str] = ...) -> None: ...

class EffectConfirmation(_message.Message):
    __slots__ = ("reason", "mismatches", "rollout_status")
    REASON_FIELD_NUMBER: _ClassVar[int]
    MISMATCHES_FIELD_NUMBER: _ClassVar[int]
    ROLLOUT_STATUS_FIELD_NUMBER: _ClassVar[int]
    reason: str
    mismatches: _containers.RepeatedCompositeFieldContainer[EffectFieldMismatch]
    rollout_status: str
    def __init__(self, reason: _Optional[str] = ..., mismatches: _Optional[_Iterable[_Union[EffectFieldMismatch, _Mapping]]] = ..., rollout_status: _Optional[str] = ...) -> None: ...

class EffectFieldMismatch(_message.Message):
    __slots__ = ("ref", "path", "expected", "observed")
    REF_FIELD_NUMBER: _ClassVar[int]
    PATH_FIELD_NUMBER: _ClassVar[int]
    EXPECTED_FIELD_NUMBER: _ClassVar[int]
    OBSERVED_FIELD_NUMBER: _ClassVar[int]
    ref: _common_pb2.ObjectRef
    path: str
    expected: str
    observed: str
    def __init__(self, ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., path: _Optional[str] = ..., expected: _Optional[str] = ..., observed: _Optional[str] = ...) -> None: ...

class ProgramToolCall(_message.Message):
    __slots__ = ("command", "at", "request_json", "response_json", "error", "summary")
    COMMAND_FIELD_NUMBER: _ClassVar[int]
    AT_FIELD_NUMBER: _ClassVar[int]
    REQUEST_JSON_FIELD_NUMBER: _ClassVar[int]
    RESPONSE_JSON_FIELD_NUMBER: _ClassVar[int]
    ERROR_FIELD_NUMBER: _ClassVar[int]
    SUMMARY_FIELD_NUMBER: _ClassVar[int]
    command: str
    at: _timestamp_pb2.Timestamp
    request_json: str
    response_json: str
    error: str
    summary: str
    def __init__(self, command: _Optional[str] = ..., at: _Optional[_Union[datetime.datetime, _timestamp_pb2.Timestamp, _Mapping]] = ..., request_json: _Optional[str] = ..., response_json: _Optional[str] = ..., error: _Optional[str] = ..., summary: _Optional[str] = ...) -> None: ...

class PlanPreImage(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class PlanPatch(_message.Message):
    __slots__ = ()
    def __init__(self) -> None: ...

class ReflectionCauseWork(_message.Message):
    __slots__ = ("cause_index", "resources", "items", "learning_basis")
    CAUSE_INDEX_FIELD_NUMBER: _ClassVar[int]
    RESOURCES_FIELD_NUMBER: _ClassVar[int]
    ITEMS_FIELD_NUMBER: _ClassVar[int]
    LEARNING_BASIS_FIELD_NUMBER: _ClassVar[int]
    cause_index: int
    resources: _containers.RepeatedCompositeFieldContainer[_common_pb2.ObjectRef]
    items: _containers.RepeatedCompositeFieldContainer[ReflectionWorkItem]
    learning_basis: str
    def __init__(self, cause_index: _Optional[int] = ..., resources: _Optional[_Iterable[_Union[_common_pb2.ObjectRef, _Mapping]]] = ..., items: _Optional[_Iterable[_Union[ReflectionWorkItem, _Mapping]]] = ..., learning_basis: _Optional[str] = ...) -> None: ...

class ReflectionWorkItem(_message.Message):
    __slots__ = ("program_id", "bindings", "disposition", "question", "reason", "resources", "evidence_phase", "program_revision", "capture_open_phase", "evaluation")
    PROGRAM_ID_FIELD_NUMBER: _ClassVar[int]
    BINDINGS_FIELD_NUMBER: _ClassVar[int]
    DISPOSITION_FIELD_NUMBER: _ClassVar[int]
    QUESTION_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    RESOURCES_FIELD_NUMBER: _ClassVar[int]
    EVIDENCE_PHASE_FIELD_NUMBER: _ClassVar[int]
    PROGRAM_REVISION_FIELD_NUMBER: _ClassVar[int]
    CAPTURE_OPEN_PHASE_FIELD_NUMBER: _ClassVar[int]
    EVALUATION_FIELD_NUMBER: _ClassVar[int]
    program_id: str
    bindings: _containers.RepeatedCompositeFieldContainer[Binding]
    disposition: str
    question: str
    reason: str
    resources: _containers.RepeatedCompositeFieldContainer[_common_pb2.ObjectRef]
    evidence_phase: str
    program_revision: str
    capture_open_phase: str
    evaluation: ProgramRun
    def __init__(self, program_id: _Optional[str] = ..., bindings: _Optional[_Iterable[_Union[Binding, _Mapping]]] = ..., disposition: _Optional[str] = ..., question: _Optional[str] = ..., reason: _Optional[str] = ..., resources: _Optional[_Iterable[_Union[_common_pb2.ObjectRef, _Mapping]]] = ..., evidence_phase: _Optional[str] = ..., program_revision: _Optional[str] = ..., capture_open_phase: _Optional[str] = ..., evaluation: _Optional[_Union[ProgramRun, _Mapping]] = ...) -> None: ...

class ReflectionEligibility(_message.Message):
    __slots__ = ("version", "causes", "unassigned", "no_repair_count")
    VERSION_FIELD_NUMBER: _ClassVar[int]
    CAUSES_FIELD_NUMBER: _ClassVar[int]
    UNASSIGNED_FIELD_NUMBER: _ClassVar[int]
    NO_REPAIR_COUNT_FIELD_NUMBER: _ClassVar[int]
    version: int
    causes: _containers.RepeatedCompositeFieldContainer[ReflectionCauseWork]
    unassigned: _containers.RepeatedCompositeFieldContainer[ReflectionWorkItem]
    no_repair_count: int
    def __init__(self, version: _Optional[int] = ..., causes: _Optional[_Iterable[_Union[ReflectionCauseWork, _Mapping]]] = ..., unassigned: _Optional[_Iterable[_Union[ReflectionWorkItem, _Mapping]]] = ..., no_repair_count: _Optional[int] = ...) -> None: ...

class PlaybookCoverage(_message.Message):
    __slots__ = ("matches", "unexplained_finding_fingerprints", "unresolved")
    MATCHES_FIELD_NUMBER: _ClassVar[int]
    UNEXPLAINED_FINDING_FINGERPRINTS_FIELD_NUMBER: _ClassVar[int]
    UNRESOLVED_FIELD_NUMBER: _ClassVar[int]
    matches: _containers.RepeatedCompositeFieldContainer[PlaybookMatch]
    unexplained_finding_fingerprints: _containers.RepeatedScalarFieldContainer[str]
    unresolved: _containers.RepeatedCompositeFieldContainer[PlaybookVerdict]
    def __init__(self, matches: _Optional[_Iterable[_Union[PlaybookMatch, _Mapping]]] = ..., unexplained_finding_fingerprints: _Optional[_Iterable[str]] = ..., unresolved: _Optional[_Iterable[_Union[PlaybookVerdict, _Mapping]]] = ...) -> None: ...

class PlaybookMatch(_message.Message):
    __slots__ = ("playbook_id", "program_revision", "bindings", "explained_finding_fingerprints", "can_mitigate", "mitigate_command", "verified_successes", "verified_failures", "retrieval")
    PLAYBOOK_ID_FIELD_NUMBER: _ClassVar[int]
    PROGRAM_REVISION_FIELD_NUMBER: _ClassVar[int]
    BINDINGS_FIELD_NUMBER: _ClassVar[int]
    EXPLAINED_FINDING_FINGERPRINTS_FIELD_NUMBER: _ClassVar[int]
    CAN_MITIGATE_FIELD_NUMBER: _ClassVar[int]
    MITIGATE_COMMAND_FIELD_NUMBER: _ClassVar[int]
    VERIFIED_SUCCESSES_FIELD_NUMBER: _ClassVar[int]
    VERIFIED_FAILURES_FIELD_NUMBER: _ClassVar[int]
    RETRIEVAL_FIELD_NUMBER: _ClassVar[int]
    playbook_id: str
    program_revision: str
    bindings: _containers.RepeatedCompositeFieldContainer[Binding]
    explained_finding_fingerprints: _containers.RepeatedScalarFieldContainer[str]
    can_mitigate: bool
    mitigate_command: str
    verified_successes: int
    verified_failures: int
    retrieval: str
    def __init__(self, playbook_id: _Optional[str] = ..., program_revision: _Optional[str] = ..., bindings: _Optional[_Iterable[_Union[Binding, _Mapping]]] = ..., explained_finding_fingerprints: _Optional[_Iterable[str]] = ..., can_mitigate: _Optional[bool] = ..., mitigate_command: _Optional[str] = ..., verified_successes: _Optional[int] = ..., verified_failures: _Optional[int] = ..., retrieval: _Optional[str] = ...) -> None: ...

class RemoveServicePort(_message.Message):
    __slots__ = ("ref", "name", "port", "protocol", "allow_empty", "reason")
    REF_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    PORT_FIELD_NUMBER: _ClassVar[int]
    PROTOCOL_FIELD_NUMBER: _ClassVar[int]
    ALLOW_EMPTY_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    ref: _common_pb2.ObjectRef
    name: str
    port: int
    protocol: str
    allow_empty: bool
    reason: str
    def __init__(self, ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., name: _Optional[str] = ..., port: _Optional[int] = ..., protocol: _Optional[str] = ..., allow_empty: _Optional[bool] = ..., reason: _Optional[str] = ...) -> None: ...

class ConfigMapCredentialRef(_message.Message):
    __slots__ = ("name", "key", "assignment")
    NAME_FIELD_NUMBER: _ClassVar[int]
    KEY_FIELD_NUMBER: _ClassVar[int]
    ASSIGNMENT_FIELD_NUMBER: _ClassVar[int]
    name: str
    key: str
    assignment: str
    def __init__(self, name: _Optional[str] = ..., key: _Optional[str] = ..., assignment: _Optional[str] = ...) -> None: ...

class CredentialRef(_message.Message):
    __slots__ = ("env", "config_map")
    ENV_FIELD_NUMBER: _ClassVar[int]
    CONFIG_MAP_FIELD_NUMBER: _ClassVar[int]
    env: str
    config_map: ConfigMapCredentialRef
    def __init__(self, env: _Optional[str] = ..., config_map: _Optional[_Union[ConfigMapCredentialRef, _Mapping]] = ...) -> None: ...

class DatabaseAuth(_message.Message):
    __slots__ = ("database", "username", "password")
    DATABASE_FIELD_NUMBER: _ClassVar[int]
    USERNAME_FIELD_NUMBER: _ClassVar[int]
    PASSWORD_FIELD_NUMBER: _ClassVar[int]
    database: str
    username: CredentialRef
    password: CredentialRef
    def __init__(self, database: _Optional[str] = ..., username: _Optional[_Union[CredentialRef, _Mapping]] = ..., password: _Optional[_Union[CredentialRef, _Mapping]] = ...) -> None: ...

class DatabaseTarget(_message.Message):
    __slots__ = ("engine", "pod", "container", "database", "auth", "shell")
    ENGINE_FIELD_NUMBER: _ClassVar[int]
    POD_FIELD_NUMBER: _ClassVar[int]
    CONTAINER_FIELD_NUMBER: _ClassVar[int]
    DATABASE_FIELD_NUMBER: _ClassVar[int]
    AUTH_FIELD_NUMBER: _ClassVar[int]
    SHELL_FIELD_NUMBER: _ClassVar[int]
    engine: str
    pod: _common_pb2.ObjectRef
    container: str
    database: str
    auth: DatabaseAuth
    shell: str
    def __init__(self, engine: _Optional[str] = ..., pod: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., container: _Optional[str] = ..., database: _Optional[str] = ..., auth: _Optional[_Union[DatabaseAuth, _Mapping]] = ..., shell: _Optional[str] = ...) -> None: ...

class DatabaseRole(_message.Message):
    __slots__ = ("database", "name")
    DATABASE_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    database: str
    name: str
    def __init__(self, database: _Optional[str] = ..., name: _Optional[str] = ...) -> None: ...

class EnsureDatabaseUser(_message.Message):
    __slots__ = ("target", "user", "roles", "password", "reason")
    TARGET_FIELD_NUMBER: _ClassVar[int]
    USER_FIELD_NUMBER: _ClassVar[int]
    ROLES_FIELD_NUMBER: _ClassVar[int]
    PASSWORD_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    target: DatabaseTarget
    user: str
    roles: _containers.RepeatedCompositeFieldContainer[DatabaseRole]
    password: CredentialRef
    reason: str
    def __init__(self, target: _Optional[_Union[DatabaseTarget, _Mapping]] = ..., user: _Optional[str] = ..., roles: _Optional[_Iterable[_Union[DatabaseRole, _Mapping]]] = ..., password: _Optional[_Union[CredentialRef, _Mapping]] = ..., reason: _Optional[str] = ...) -> None: ...

class PatchObject(_message.Message):
    __slots__ = ("ref", "type", "patch_json", "edits", "reason")
    REF_FIELD_NUMBER: _ClassVar[int]
    TYPE_FIELD_NUMBER: _ClassVar[int]
    PATCH_JSON_FIELD_NUMBER: _ClassVar[int]
    EDITS_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    ref: _common_pb2.ObjectRef
    type: str
    patch_json: bytes
    edits: _containers.RepeatedCompositeFieldContainer[ListEdit]
    reason: str
    def __init__(self, ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., type: _Optional[str] = ..., patch_json: _Optional[bytes] = ..., edits: _Optional[_Iterable[_Union[ListEdit, _Mapping]]] = ..., reason: _Optional[str] = ...) -> None: ...

class ListEdit(_message.Message):
    __slots__ = ("path", "match_json", "op", "value_json")
    PATH_FIELD_NUMBER: _ClassVar[int]
    MATCH_JSON_FIELD_NUMBER: _ClassVar[int]
    OP_FIELD_NUMBER: _ClassVar[int]
    VALUE_JSON_FIELD_NUMBER: _ClassVar[int]
    path: str
    match_json: bytes
    op: str
    value_json: bytes
    def __init__(self, path: _Optional[str] = ..., match_json: _Optional[bytes] = ..., op: _Optional[str] = ..., value_json: _Optional[bytes] = ...) -> None: ...

class ApplyObject(_message.Message):
    __slots__ = ("ref", "object_json", "mode", "reason")
    REF_FIELD_NUMBER: _ClassVar[int]
    OBJECT_JSON_FIELD_NUMBER: _ClassVar[int]
    MODE_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    ref: _common_pb2.ObjectRef
    object_json: bytes
    mode: str
    reason: str
    def __init__(self, ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., object_json: _Optional[bytes] = ..., mode: _Optional[str] = ..., reason: _Optional[str] = ...) -> None: ...

class KubernetesRequest(_message.Message):
    __slots__ = ("ref", "method", "path", "query", "content_type", "body", "reason")
    class QueryEntry(_message.Message):
        __slots__ = ("key", "value")
        KEY_FIELD_NUMBER: _ClassVar[int]
        VALUE_FIELD_NUMBER: _ClassVar[int]
        key: str
        value: str
        def __init__(self, key: _Optional[str] = ..., value: _Optional[str] = ...) -> None: ...
    REF_FIELD_NUMBER: _ClassVar[int]
    METHOD_FIELD_NUMBER: _ClassVar[int]
    PATH_FIELD_NUMBER: _ClassVar[int]
    QUERY_FIELD_NUMBER: _ClassVar[int]
    CONTENT_TYPE_FIELD_NUMBER: _ClassVar[int]
    BODY_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    ref: _common_pb2.ObjectRef
    method: str
    path: str
    query: _containers.ScalarMap[str, str]
    content_type: str
    body: bytes
    reason: str
    def __init__(self, ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., method: _Optional[str] = ..., path: _Optional[str] = ..., query: _Optional[_Mapping[str, str]] = ..., content_type: _Optional[str] = ..., body: _Optional[bytes] = ..., reason: _Optional[str] = ...) -> None: ...

class WaitFor(_message.Message):
    __slots__ = ("ref", "path", "equals_json", "timeout", "interval")
    REF_FIELD_NUMBER: _ClassVar[int]
    PATH_FIELD_NUMBER: _ClassVar[int]
    EQUALS_JSON_FIELD_NUMBER: _ClassVar[int]
    TIMEOUT_FIELD_NUMBER: _ClassVar[int]
    INTERVAL_FIELD_NUMBER: _ClassVar[int]
    ref: _common_pb2.ObjectRef
    path: str
    equals_json: bytes
    timeout: _duration_pb2.Duration
    interval: _duration_pb2.Duration
    def __init__(self, ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., path: _Optional[str] = ..., equals_json: _Optional[bytes] = ..., timeout: _Optional[_Union[datetime.timedelta, _duration_pb2.Duration, _Mapping]] = ..., interval: _Optional[_Union[datetime.timedelta, _duration_pb2.Duration, _Mapping]] = ...) -> None: ...

class Command(_message.Message):
    __slots__ = ("pod", "container", "args", "stdin")
    POD_FIELD_NUMBER: _ClassVar[int]
    CONTAINER_FIELD_NUMBER: _ClassVar[int]
    ARGS_FIELD_NUMBER: _ClassVar[int]
    STDIN_FIELD_NUMBER: _ClassVar[int]
    pod: _common_pb2.ObjectRef
    container: str
    args: _containers.RepeatedScalarFieldContainer[str]
    stdin: str
    def __init__(self, pod: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., container: _Optional[str] = ..., args: _Optional[_Iterable[str]] = ..., stdin: _Optional[str] = ...) -> None: ...

class HttpRequest(_message.Message):
    __slots__ = ("pod", "container", "method", "url", "headers", "body", "bearer", "header_env")
    class HeadersEntry(_message.Message):
        __slots__ = ("key", "value")
        KEY_FIELD_NUMBER: _ClassVar[int]
        VALUE_FIELD_NUMBER: _ClassVar[int]
        key: str
        value: str
        def __init__(self, key: _Optional[str] = ..., value: _Optional[str] = ...) -> None: ...
    class HeaderEnvEntry(_message.Message):
        __slots__ = ("key", "value")
        KEY_FIELD_NUMBER: _ClassVar[int]
        VALUE_FIELD_NUMBER: _ClassVar[int]
        key: str
        value: CredentialRef
        def __init__(self, key: _Optional[str] = ..., value: _Optional[_Union[CredentialRef, _Mapping]] = ...) -> None: ...
    POD_FIELD_NUMBER: _ClassVar[int]
    CONTAINER_FIELD_NUMBER: _ClassVar[int]
    METHOD_FIELD_NUMBER: _ClassVar[int]
    URL_FIELD_NUMBER: _ClassVar[int]
    HEADERS_FIELD_NUMBER: _ClassVar[int]
    BODY_FIELD_NUMBER: _ClassVar[int]
    BEARER_FIELD_NUMBER: _ClassVar[int]
    HEADER_ENV_FIELD_NUMBER: _ClassVar[int]
    pod: _common_pb2.ObjectRef
    container: str
    method: str
    url: str
    headers: _containers.ScalarMap[str, str]
    body: str
    bearer: CredentialRef
    header_env: _containers.MessageMap[str, CredentialRef]
    def __init__(self, pod: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., container: _Optional[str] = ..., method: _Optional[str] = ..., url: _Optional[str] = ..., headers: _Optional[_Mapping[str, str]] = ..., body: _Optional[str] = ..., bearer: _Optional[_Union[CredentialRef, _Mapping]] = ..., header_env: _Optional[_Mapping[str, CredentialRef]] = ...) -> None: ...

class EnsureExec(_message.Message):
    __slots__ = ("observe", "ensure", "expect", "reason")
    OBSERVE_FIELD_NUMBER: _ClassVar[int]
    ENSURE_FIELD_NUMBER: _ClassVar[int]
    EXPECT_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    observe: Command
    ensure: Command
    expect: int
    reason: str
    def __init__(self, observe: _Optional[_Union[Command, _Mapping]] = ..., ensure: _Optional[_Union[Command, _Mapping]] = ..., expect: _Optional[int] = ..., reason: _Optional[str] = ...) -> None: ...

class EnsureHttp(_message.Message):
    __slots__ = ("observe", "ensure", "expect", "reason")
    OBSERVE_FIELD_NUMBER: _ClassVar[int]
    ENSURE_FIELD_NUMBER: _ClassVar[int]
    EXPECT_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    observe: HttpRequest
    ensure: HttpRequest
    expect: int
    reason: str
    def __init__(self, observe: _Optional[_Union[HttpRequest, _Mapping]] = ..., ensure: _Optional[_Union[HttpRequest, _Mapping]] = ..., expect: _Optional[int] = ..., reason: _Optional[str] = ...) -> None: ...

class RunJob(_message.Message):
    __slots__ = ("object", "completion")
    OBJECT_FIELD_NUMBER: _ClassVar[int]
    COMPLETION_FIELD_NUMBER: _ClassVar[int]
    object: ApplyObject
    completion: WaitFor
    def __init__(self, object: _Optional[_Union[ApplyObject, _Mapping]] = ..., completion: _Optional[_Union[WaitFor, _Mapping]] = ...) -> None: ...

class StoreTarget(_message.Message):
    __slots__ = ("component", "engine", "pod", "container", "port")
    COMPONENT_FIELD_NUMBER: _ClassVar[int]
    ENGINE_FIELD_NUMBER: _ClassVar[int]
    POD_FIELD_NUMBER: _ClassVar[int]
    CONTAINER_FIELD_NUMBER: _ClassVar[int]
    PORT_FIELD_NUMBER: _ClassVar[int]
    component: str
    engine: str
    pod: _common_pb2.ObjectRef
    container: str
    port: int
    def __init__(self, component: _Optional[str] = ..., engine: _Optional[str] = ..., pod: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., container: _Optional[str] = ..., port: _Optional[int] = ...) -> None: ...

class DataScope(_message.Message):
    __slots__ = ("database", "collection", "selector", "limit")
    DATABASE_FIELD_NUMBER: _ClassVar[int]
    COLLECTION_FIELD_NUMBER: _ClassVar[int]
    SELECTOR_FIELD_NUMBER: _ClassVar[int]
    LIMIT_FIELD_NUMBER: _ClassVar[int]
    database: str
    collection: str
    selector: str
    limit: int
    def __init__(self, database: _Optional[str] = ..., collection: _Optional[str] = ..., selector: _Optional[str] = ..., limit: _Optional[int] = ...) -> None: ...

class StoreBackup(_message.Message):
    __slots__ = ("id", "target", "scope", "reason")
    ID_FIELD_NUMBER: _ClassVar[int]
    TARGET_FIELD_NUMBER: _ClassVar[int]
    SCOPE_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    id: str
    target: StoreTarget
    scope: DataScope
    reason: str
    def __init__(self, id: _Optional[str] = ..., target: _Optional[_Union[StoreTarget, _Mapping]] = ..., scope: _Optional[_Union[DataScope, _Mapping]] = ..., reason: _Optional[str] = ...) -> None: ...

class InvalidateDerived(_message.Message):
    __slots__ = ("target", "scope", "reason")
    TARGET_FIELD_NUMBER: _ClassVar[int]
    SCOPE_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    target: StoreTarget
    scope: DataScope
    reason: str
    def __init__(self, target: _Optional[_Union[StoreTarget, _Mapping]] = ..., scope: _Optional[_Union[DataScope, _Mapping]] = ..., reason: _Optional[str] = ...) -> None: ...

class MemberPredicate(_message.Message):
    __slots__ = ("not_digits", "missing_key", "not_in")
    NOT_DIGITS_FIELD_NUMBER: _ClassVar[int]
    MISSING_KEY_FIELD_NUMBER: _ClassVar[int]
    IN_FIELD_NUMBER: _ClassVar[int]
    NOT_IN_FIELD_NUMBER: _ClassVar[int]
    not_digits: bool
    missing_key: str
    not_in: _containers.RepeatedScalarFieldContainer[str]
    def __init__(self, not_digits: _Optional[bool] = ..., missing_key: _Optional[str] = ..., not_in: _Optional[_Iterable[str]] = ..., **kwargs) -> None: ...

class RepairData(_message.Message):
    __slots__ = ("target", "scope", "statement", "expect_min", "expect_max", "backup", "reason", "member_predicate", "copy_from")
    TARGET_FIELD_NUMBER: _ClassVar[int]
    SCOPE_FIELD_NUMBER: _ClassVar[int]
    STATEMENT_FIELD_NUMBER: _ClassVar[int]
    EXPECT_MIN_FIELD_NUMBER: _ClassVar[int]
    EXPECT_MAX_FIELD_NUMBER: _ClassVar[int]
    BACKUP_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    MEMBER_PREDICATE_FIELD_NUMBER: _ClassVar[int]
    COPY_FROM_FIELD_NUMBER: _ClassVar[int]
    target: StoreTarget
    scope: DataScope
    statement: str
    expect_min: int
    expect_max: int
    backup: str
    reason: str
    member_predicate: MemberPredicate
    copy_from: DataScope
    def __init__(self, target: _Optional[_Union[StoreTarget, _Mapping]] = ..., scope: _Optional[_Union[DataScope, _Mapping]] = ..., statement: _Optional[str] = ..., expect_min: _Optional[int] = ..., expect_max: _Optional[int] = ..., backup: _Optional[str] = ..., reason: _Optional[str] = ..., member_predicate: _Optional[_Union[MemberPredicate, _Mapping]] = ..., copy_from: _Optional[_Union[DataScope, _Mapping]] = ...) -> None: ...

class RestoreBackup(_message.Message):
    __slots__ = ("target", "backup", "reason")
    TARGET_FIELD_NUMBER: _ClassVar[int]
    BACKUP_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    target: StoreTarget
    backup: str
    reason: str
    def __init__(self, target: _Optional[_Union[StoreTarget, _Mapping]] = ..., backup: _Optional[str] = ..., reason: _Optional[str] = ...) -> None: ...

class StoreItem(_message.Message):
    __slots__ = ("kind", "scope", "name", "value")
    KIND_FIELD_NUMBER: _ClassVar[int]
    SCOPE_FIELD_NUMBER: _ClassVar[int]
    NAME_FIELD_NUMBER: _ClassVar[int]
    VALUE_FIELD_NUMBER: _ClassVar[int]
    kind: str
    scope: str
    name: str
    value: str
    def __init__(self, kind: _Optional[str] = ..., scope: _Optional[str] = ..., name: _Optional[str] = ..., value: _Optional[str] = ...) -> None: ...

class StoreItemChange(_message.Message):
    __slots__ = ("before", "after")
    BEFORE_FIELD_NUMBER: _ClassVar[int]
    AFTER_FIELD_NUMBER: _ClassVar[int]
    before: StoreItem
    after: StoreItem
    def __init__(self, before: _Optional[_Union[StoreItem, _Mapping]] = ..., after: _Optional[_Union[StoreItem, _Mapping]] = ...) -> None: ...

class RestoreStoreItem(_message.Message):
    __slots__ = ("target", "change", "end_sessions", "reason")
    TARGET_FIELD_NUMBER: _ClassVar[int]
    CHANGE_FIELD_NUMBER: _ClassVar[int]
    END_SESSIONS_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    target: StoreTarget
    change: StoreItemChange
    end_sessions: bool
    reason: str
    def __init__(self, target: _Optional[_Union[StoreTarget, _Mapping]] = ..., change: _Optional[_Union[StoreItemChange, _Mapping]] = ..., end_sessions: _Optional[bool] = ..., reason: _Optional[str] = ...) -> None: ...

class StoreCredentialInputs(_message.Message):
    __slots__ = ("user", "password", "database", "uri")
    USER_FIELD_NUMBER: _ClassVar[int]
    PASSWORD_FIELD_NUMBER: _ClassVar[int]
    DATABASE_FIELD_NUMBER: _ClassVar[int]
    URI_FIELD_NUMBER: _ClassVar[int]
    user: str
    password: str
    database: str
    uri: str
    def __init__(self, user: _Optional[str] = ..., password: _Optional[str] = ..., database: _Optional[str] = ..., uri: _Optional[str] = ...) -> None: ...

class CheckStoreCredential(_message.Message):
    __slots__ = ("target", "client", "container", "credential", "reason")
    TARGET_FIELD_NUMBER: _ClassVar[int]
    CLIENT_FIELD_NUMBER: _ClassVar[int]
    CONTAINER_FIELD_NUMBER: _ClassVar[int]
    CREDENTIAL_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    target: StoreTarget
    client: _common_pb2.ObjectRef
    container: str
    credential: StoreCredentialInputs
    reason: str
    def __init__(self, target: _Optional[_Union[StoreTarget, _Mapping]] = ..., client: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., container: _Optional[str] = ..., credential: _Optional[_Union[StoreCredentialInputs, _Mapping]] = ..., reason: _Optional[str] = ...) -> None: ...

class RunScript(_message.Message):
    __slots__ = ("script", "env", "timeout", "reason")
    class EnvEntry(_message.Message):
        __slots__ = ("key", "value")
        KEY_FIELD_NUMBER: _ClassVar[int]
        VALUE_FIELD_NUMBER: _ClassVar[int]
        key: str
        value: PlanValue
        def __init__(self, key: _Optional[str] = ..., value: _Optional[_Union[PlanValue, _Mapping]] = ...) -> None: ...
    SCRIPT_FIELD_NUMBER: _ClassVar[int]
    ENV_FIELD_NUMBER: _ClassVar[int]
    TIMEOUT_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    script: str
    env: _containers.MessageMap[str, PlanValue]
    timeout: _duration_pb2.Duration
    reason: str
    def __init__(self, script: _Optional[str] = ..., env: _Optional[_Mapping[str, PlanValue]] = ..., timeout: _Optional[_Union[datetime.timedelta, _duration_pb2.Duration, _Mapping]] = ..., reason: _Optional[str] = ...) -> None: ...

class SyncWebhookCA(_message.Message):
    __slots__ = ("ref", "webhook", "secret_namespace", "secret_name", "secret_key", "reason")
    REF_FIELD_NUMBER: _ClassVar[int]
    WEBHOOK_FIELD_NUMBER: _ClassVar[int]
    SECRET_NAMESPACE_FIELD_NUMBER: _ClassVar[int]
    SECRET_NAME_FIELD_NUMBER: _ClassVar[int]
    SECRET_KEY_FIELD_NUMBER: _ClassVar[int]
    REASON_FIELD_NUMBER: _ClassVar[int]
    ref: _common_pb2.ObjectRef
    webhook: str
    secret_namespace: str
    secret_name: str
    secret_key: str
    reason: str
    def __init__(self, ref: _Optional[_Union[_common_pb2.ObjectRef, _Mapping]] = ..., webhook: _Optional[str] = ..., secret_namespace: _Optional[str] = ..., secret_name: _Optional[str] = ..., secret_key: _Optional[str] = ..., reason: _Optional[str] = ...) -> None: ...
