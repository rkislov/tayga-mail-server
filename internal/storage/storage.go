package storage

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"time"

	"github.com/tayga/tms/internal/calutil"
	"github.com/tayga/tms/internal/travel"
)

var (
	ErrMessageChanged = errors.New("message changed during operation")
	ErrNoteConflict   = errors.New("note revision conflict")
	ErrNotFound       = errors.New("not found")
	ErrAlreadyExists  = errors.New("already exists")
	ErrUnauthorized   = errors.New("unauthorized")
	ErrQuotaExceeded  = errors.New("mailbox quota exceeded")
)

// Driver is the storage abstraction shared by protocol handlers.
type Driver interface {
	DirectoryState(context.Context, string) (DirectoryState, error)
	ExpireDirectoryStates(context.Context) error
	SaveDirectoryState(context.Context, string, int64, int64) (DirectoryState, error)
	DirectoryDue(context.Context, string, int64, string, int) ([]DirectoryUser, error)
	ListOutlookApps(context.Context, string) ([]OutlookApp, error)
	GetOutlookApp(context.Context, string, string) (*OutlookApp, error)
	UninstallMatchingOutlookApp(context.Context, string, string, []byte) error
	InstallOutlookApp(context.Context, string, string, []byte) error
	DisableOutlookApp(context.Context, string, string) error
	UninstallOutlookApp(context.Context, string, string) error
	CreateAndroidInvite(context.Context, AndroidDevice, string) error
	EnrollAndroidDevice(context.Context, string, string, AndroidDeviceInfo) error
	AndroidDeviceByCredential(context.Context, string) (*AndroidDevice, error)
	GetAndroidDevice(context.Context, string) (*AndroidDevice, error)
	ListAndroidDevices(context.Context) ([]*AndroidDevice, error)
	CheckInAndroidDevice(context.Context, string, AndroidDeviceInfo) (*AndroidDevice, error)
	DeleteAndroidTokens(context.Context, string) error
	ChangeAndroidDevice(context.Context, *AndroidDevice, string, string, AndroidPolicy) error
	ClientCertificatePolicy(context.Context, string) (ClientCertificatePolicy, error)
	SetClientCertificatePolicy(context.Context, string, bool) error
	ListClientCertificates(context.Context, string) ([]ClientCertificate, error)
	InsertClientCertificate(context.Context, string, int64, ClientCertificate) error
	RevokeClientCertificate(context.Context, string, string) error
	ClientCertificateUser(context.Context, string, int64) (string, bool, error)
	SIPQueueMemberships(context.Context, string, string) (map[string]SIPQueueMembership, error)
	SIPQueueMembership(context.Context, string, string, string, bool) (SIPQueueMembership, error)
	SetSIPQueueMembership(context.Context, string, string, string, SIPQueueMembership) error
	SIPQueueAgents(context.Context, string) (map[string]SIPQueueAgent, error)
	SIPWrapupActive(context.Context, string, string, int64) (bool, error)
	ActiveSIPWrapups(context.Context, string, int64) (map[string]bool, error)
	ListSIPWrapups(context.Context, string, string) ([]SIPQueueWrapUp, error)
	CompleteSIPWrapup(context.Context, string, string, string, string, string, int64) error
	SaveSIPQueueCall(context.Context, SIPQueueCall, map[string]SIPQueueCallAgent) error
	SIPQueueStats(context.Context, string, int64, int64) (SIPQueueStats, error)
	SaveSIPQueueCallback(context.Context, SIPQueueCallback) error
	RescheduleSIPQueueCallback(context.Context, SIPQueueCallback, string, string, int64) (bool, error)
	GetSIPQueueCallback(context.Context, string, string) (SIPQueueCallback, error)
	BeginSIPQueueCallback(context.Context, string, string, int64) (bool, error)
	EndSIPQueueCallback(context.Context, SIPQueueCall, map[string]SIPQueueCallAgent, string, string, string, int64) error
	RestoreSIPQueueCallbacks(context.Context, int64) ([]SIPQueueCallback, error)
	ListSIPQueueCallbacks(context.Context, string) ([]SIPQueueCallback, error)
	ListSIPExtensions(context.Context, string) ([]SIPDirectoryEntry, error)
	AppendSIPRecording(context.Context, SIPMedia, int, []byte, []byte) error
	OpenSIPMedia(context.Context, string, string, string, string) (io.ReadSeeker, error)
	SaveSIPMedia(context.Context, SIPMedia, []byte) error
	ListSIPMedia(context.Context, string, string, string) ([]SIPMedia, error)
	ReadSIPMedia(context.Context, string, string, string, string) ([]byte, error)
	ListSIPRouting(context.Context) ([]SIPRoutingRecord, error)
	ChangeSIPRouting(context.Context, string, string, int64, func([]SIPRoutingRecord) (string, error)) ([]SIPRoutingRecord, error)
	SaveSIPCallLog(context.Context, SIPCallLogRecord) error
	ListSIPCallLog(context.Context, SIPCallLogFilter) ([]string, error)
	PruneSIPCallLog(context.Context, int64) error
	GetSIPExtension(context.Context, string) (*SIPExtension, error)
	FindSIPExtension(context.Context, string, string) (*SIPExtension, error)
	SaveSIPExtension(context.Context, *User, *SIPExtension) error
	DeleteSIPExtension(context.Context, string) error
	SetSIPCallForward(context.Context, *SIPExtension, SIPForwardCondition, string) error
	SetSIPCallWaiting(context.Context, *SIPExtension, bool) error
	SetSIPDoNotDisturb(context.Context, *SIPExtension, bool) error
	SaveSIPCall(context.Context, SIPCall) error
	ListSIPCalls(context.Context, string, string) ([]SIPCall, error)
	PendingCalendarDeliveriesForNode(context.Context, BackgroundOwner) ([]CalendarDelivery, error)
	ClaimCalendarDeliveryByID(context.Context, string, *BackgroundOwner) (*CalendarDelivery, error)
	CommitLocalCalendarDelivery(context.Context, *CalendarDelivery, func() (*Message, error)) error
	PendingTravelJobsForNode(context.Context, BackgroundOwner) ([]TravelJob, error)
	ClaimTravelJobByID(context.Context, string, *BackgroundOwner) (*TravelJob, error)
	CommitWelcomeDelivery(context.Context, *CalendarDelivery, func() (*Message, error)) error
	WelcomeDeliveryStats(context.Context, string, string) (WelcomeDeliveryStats, error)
	GetWelcomeTemplate(context.Context, string, string) (*WelcomeTemplate, error)
	ChangeWelcomeTemplate(context.Context, string, string, string, WelcomeChange) (*WelcomeTemplate, error)
	ListWelcomeTemplates(context.Context, string) ([]WelcomeTemplate, error)
	ImportWelcomeTemplate(context.Context, WelcomeTemplate) error

	TravelMode(context.Context, string) (string, error)
	SetTravelMode(context.Context, string, string) error
	ClaimTravelJob(context.Context) (*TravelJob, error)
	FinishTravelJob(context.Context, *TravelJob, string, bool) error
	RecordTravelCandidates(context.Context, string, string, []*travel.Ticket) ([]TravelCandidate, error)
	ListTravelCandidates(context.Context, string, string, int, int) ([]TravelCandidate, int, error)
	GetTravelCandidate(context.Context, string, string) (*TravelCandidate, error)
	SaveTravelEvent(context.Context, string, string, time.Time, time.Time, string, bool) (*CalendarObject, error)
	IgnoreTravelCandidate(context.Context, string, string) error

	ListTasks(context.Context, string) ([]Task, error)
	GetTask(context.Context, string, string) (*Task, error)
	TaskAssignees(context.Context, string, string, int, int) ([]TaskPerson, int, error)
	AssignTask(context.Context, string, string, string, string, int64) (*Task, error)
	TaskHistory(context.Context, string, string, int, int) ([]TaskEvent, int, error)
	TaskNotifications(context.Context, string, int, int) ([]TaskNotification, int, int, error)
	ReadTaskNotification(context.Context, string, string) error
	PendingTaskNotifications(context.Context) ([]TaskNotification, error)
	DispatchTaskNotification(context.Context, string) error
	SaveTask(context.Context, string, *Task) error
	CreateFlowSyncTask(context.Context, string, string, string, *Task) (string, error)
	DeleteTask(context.Context, string, string) error
	DeleteTaskVersion(context.Context, string, string, int64) error
	CreateEWSTask(context.Context, string, string, *Task) (string, error)

	EWSMailMetadata(context.Context, string) (string, error)
	EWSMailboxMetadata(context.Context, string) (map[string]string, error)
	UpdateEWSMailMetadata(context.Context, string, string, string, ...string) error
	SaveMetricSample(context.Context, string, MetricSample) error
	MetricHistory(context.Context, string, int64) ([]MetricSample, error)
	PruneMetricHistory(context.Context, int64) error

	Ping(ctx context.Context) error
	Close() error
	Migrate(ctx context.Context) error

	CreateTenant(ctx context.Context, name string) (*Tenant, error)
	InsertTenant(ctx context.Context, t *Tenant) (*Tenant, error)
	GetTenantByName(ctx context.Context, name string) (*Tenant, error)
	GetTenantByID(ctx context.Context, id string) (*Tenant, error)
	DeleteTenant(ctx context.Context, id string) error
	ListTenants(ctx context.Context) ([]*Tenant, error)

	CreateDomain(ctx context.Context, tenantID, name string) (*Domain, error)
	InsertDomain(ctx context.Context, d *Domain) (*Domain, error)
	GetDomainByName(ctx context.Context, name string) (*Domain, error)
	GetDomainByID(ctx context.Context, id string) (*Domain, error)
	ListDomainsByTenant(ctx context.Context, tenantID string) ([]*Domain, error)
	CountUsersByDomain(ctx context.Context, domainID string) (int, error)
	DeleteDomain(ctx context.Context, tenantID, domainID string) error
	UpdateDomainMigration(ctx context.Context, domainID, migrationEnabled string) error

	CreateUser(ctx context.Context, u *User) (*User, error)
	UpdateUserRoles(ctx context.Context, userID, roles string) error
	UpdateUserServiceClass(ctx context.Context, userID, serviceClassID string) error
	UpdateUserMigration(ctx context.Context, userID, migrationEnabled string) error
	GetUserByEmail(ctx context.Context, email string) (*User, error)
	GetUserByID(ctx context.Context, id string) (*User, error)
	UpdateUserPassword(ctx context.Context, userID, passwordHash string) error
	UpdateUserProfile(ctx context.Context, userID, displayName string) error
	UpdateUserQuota(ctx context.Context, userID string, quotaBytes int64) error
	UpdateUserEnabled(ctx context.Context, userID string, enabled bool) error
	DeleteUser(ctx context.Context, userID string) error
	ListUsersByTenant(ctx context.Context, tenantID string) ([]*User, error)
	ListUsersByDomain(ctx context.Context, domainID string) ([]*User, error)
	CreateCalendarResource(ctx context.Context, res *CalendarResource) (*CalendarResource, error)
	UpdateCalendarResource(ctx context.Context, res *CalendarResource) error
	DeleteCalendarResource(ctx context.Context, id string) error
	GetCalendarResource(ctx context.Context, id string) (*CalendarResource, error)
	GetCalendarResourceByEmail(ctx context.Context, email string) (*CalendarResource, error)
	GetCalendarResourceByUserID(ctx context.Context, userID string) (*CalendarResource, error)
	ListCalendarResourcesByDomain(ctx context.Context, domainID string, enabledOnly bool) ([]*CalendarResource, error)
	ListCalendarResourcesByTenant(ctx context.Context, tenantID string, enabledOnly bool) ([]*CalendarResource, error)
	CreateCalendarAttachment(ctx context.Context, a *CalendarAttachment) (*CalendarAttachment, error)
	SaveCalendarClientAttachments(ctx context.Context, actorID string, o *CalendarObject, files []*CalendarAttachment) (*CalendarObject, error)
	DeleteCalendarClientAttachments(ctx context.Context, actorID string, o *CalendarObject, files []*CalendarAttachment) (*CalendarObject, error)
	GetCalendarAttachment(ctx context.Context, id string) (*CalendarAttachment, error)
	ListCalendarAttachments(ctx context.Context, calendarObjectID string) ([]*CalendarAttachment, error)
	ListCalendarEventAttachments(ctx context.Context, calendarObjectID string) ([]*CalendarAttachment, error)
	CalendarAttachmentSharedWith(ctx context.Context, attachmentID, userID string) (bool, error)
	CalendarAttachmentLinks(ctx context.Context, objectID, userID string) ([]CalendarAttachmentLink, error)
	CalendarDownloadAttachment(ctx context.Context, token string) (*CalendarAttachment, error)
	DeleteCalendarAttachment(ctx context.Context, id string) error
	SumMailboxBytes(ctx context.Context, userID string) (int64, error)
	MessageExistsByMessageID(ctx context.Context, mailboxID, messageID string, size int64) (bool, error)
	CalendarObjectExistsByUID(ctx context.Context, calendarID, uid string) (bool, error)
	AddressObjectExistsByUID(ctx context.Context, bookID, uid string) (bool, error)

	SetDomainAdminDomains(ctx context.Context, userID string, domainIDs []string) error
	ListDomainAdminDomains(ctx context.Context, userID string) ([]string, error)
	UserAdministersDomain(ctx context.Context, userID, domainID string) (bool, error)

	ListFileSpaceIDs(ctx context.Context) ([]string, error)
	SnapshotFileSpace(ctx context.Context, id string) (*FileSpaceSnapshot, error)
	ValidateFileSpaceSnapshot(ctx context.Context, snapshot *FileSpaceSnapshot) error
	RestoreFileSpaceSnapshot(ctx context.Context, snapshot *FileSpaceSnapshot, operation string) error
	FileSpaceRestoreCommitted(ctx context.Context, operation string) (bool, error)
	GetFileSpace(ctx context.Context, id string) (*FileSpace, error)
	ListFileSpaces(ctx context.Context, userID string) ([]*FileSpace, error)
	ListSpaceProducts(context.Context, string, string, string) ([]SpaceProduct, error)
	SetSpaceProduct(context.Context, string, SpaceProduct) error
	RemoveDeletedSpaceProduct(context.Context, SpaceProduct) error
	FileSpaceRights(ctx context.Context, id, userID string) (string, error)
	SaveFileSpace(ctx context.Context, actor string, space *FileSpace) (*FileSpace, error)

	SetFileAccess(ctx context.Context, ownerID, path, granteeID, rights string) error
	DeleteFileAccess(ctx context.Context, ownerID, path, granteeID string) error
	ListFileAccess(ctx context.Context, ownerID, granteeID string) ([]FileAccess, error)
	RetargetFileReferences(ctx context.Context, ownerID, from, to string) error
	CreateFileShare(ctx context.Context, sh *FileShare) (*FileShare, error)
	GetFileShareByToken(ctx context.Context, token string) (*FileShare, error)
	GetFileShareByID(ctx context.Context, id string) (*FileShare, error)
	ListFileShares(ctx context.Context, userID string) ([]*FileShare, error)
	DeleteFileShare(ctx context.Context, userID, id string) error
	IncrementFileShareDownload(ctx context.Context, id string) error

	UpsertMailboxDelegate(ctx context.Context, d *MailboxDelegate, mode ...string) error
	ListMailboxDelegates(ctx context.Context, ownerID string) ([]*MailboxDelegate, error)
	ListDelegationsFor(ctx context.Context, delegateID string) ([]*MailboxDelegate, error)
	GetMailboxDelegate(ctx context.Context, ownerID, delegateID string) (*MailboxDelegate, error)
	DeleteMailboxDelegate(ctx context.Context, ownerID, delegateID string) error

	SetMailboxACL(ctx context.Context, mailboxID, granteeUserID, rights string) error
	DeleteMailboxACL(ctx context.Context, mailboxID, granteeUserID string) error
	ListMailboxACL(ctx context.Context, mailboxID string) ([]*MailboxACLEntry, error)
	MailboxRightsForUser(ctx context.Context, mailboxID, userID string) (string, error)
	ListSharedMailboxes(ctx context.Context, userID string) ([]*Mailbox, error)

	SetCalendarACL(ctx context.Context, calendarID, granteeUserID, rights string) error
	DeleteCalendarACL(ctx context.Context, calendarID, granteeUserID string) error
	ListCalendarACL(ctx context.Context, calendarID string) ([]*CalendarACLEntry, error)
	CalendarRightsForUser(ctx context.Context, calendarID, userID string) (string, error)
	ListSharedCalendars(ctx context.Context, userID string) ([]*Calendar, error)

	CreateServiceClass(ctx context.Context, sc *ServiceClass) (*ServiceClass, error)
	UpdateServiceClass(ctx context.Context, sc *ServiceClass) error
	DeleteServiceClass(ctx context.Context, tenantID, id string) error
	GetServiceClass(ctx context.Context, id string) (*ServiceClass, error)
	ListServiceClasses(ctx context.Context, tenantID string) ([]*ServiceClass, error)

	CreateAlias(ctx context.Context, domainID, userID, localPart string) (*Alias, error)
	SaveAlias(ctx context.Context, alias *Alias) (*Alias, error)
	ListAliases(ctx context.Context, userID string) ([]*Alias, error)
	DeleteAlias(ctx context.Context, domainID, userID, id string) error
	ListDomainAliases(ctx context.Context, domainID string) ([]*DomainAlias, error)
	SaveDomainAlias(ctx context.Context, alias *DomainAlias) (*DomainAlias, error)
	DeleteDomainAlias(ctx context.Context, domainID, id string) error
	ResolveMailDomain(ctx context.Context, name string) (*Domain, error)
	SenderAddresses(ctx context.Context, userID string) ([]string, error)
	CanSendFrom(ctx context.Context, userID, email string) (bool, error)
	ResolveRecipient(ctx context.Context, email string) (*User, error)
	ResolveRecipients(ctx context.Context, email string) ([]*User, error)
	ListDirectoryGroups(ctx context.Context, domainID string) ([]*DirectoryGroup, error)
	SaveDirectoryGroup(ctx context.Context, group *DirectoryGroup) (*DirectoryGroup, error)
	DeleteDirectoryGroup(ctx context.Context, domainID, id string, revision int64) error
	GetDirectorySource(ctx context.Context, domainID string) (*DirectorySource, error)
	SaveDirectorySource(ctx context.Context, domainID string, source DirectorySource) (*DirectorySource, error)
	ApplyDirectoryImport(ctx context.Context, domainID string, revision int64, groups []DirectoryImportGroup) (*DirectorySource, error)
	ValidateDirectoryImport(ctx context.Context, domainID string, revision int64, groups []DirectoryImportGroup) error
	RecordDirectoryImportError(ctx context.Context, domainID string, revision int64, message string) error

	EnsureMailbox(ctx context.Context, userID, name, path string) (*Mailbox, error)
	GetMailbox(ctx context.Context, userID, name string) (*Mailbox, error)
	GetMailboxByID(ctx context.Context, id string) (*Mailbox, error)
	ListMailboxes(ctx context.Context, userID string) ([]*Mailbox, error)
	CreateMailbox(ctx context.Context, userID, name, path string) (*Mailbox, error)
	DeleteMailbox(ctx context.Context, userID, name string) error
	RenameMailbox(ctx context.Context, userID, oldName, newName, newPath string) error

	InsertCopiedMessage(ctx context.Context, msg *Message, sourceMailboxID string) (*Message, error)
	InsertMessage(ctx context.Context, msg *Message) (*Message, error)
	GetMessageByID(ctx context.Context, id string) (*Message, error)
	MessagesByInternetMessageIDs(context.Context, string, []string) ([]*Message, error)
	GetMessageByUID(ctx context.Context, mailboxID string, uid int64) (*Message, error)
	ListMessages(ctx context.Context, mailboxID string) ([]*Message, error)
	UpdateMessageFlags(ctx context.Context, messageID, flags string) error
	UpdateMessagePath(ctx context.Context, messageID, filePath string) error
	UpdateMessageArchiveMeta(ctx context.Context, messageID, filePath string, size int64, archived bool, subject, fromAddr, toAddr, dateHdr string) error
	UpdateMessageHeaders(ctx context.Context, messageID, subject, fromAddr, toAddr, dateHdr string) error
	UpsertMessageSearch(ctx context.Context, messageID, subject, fromAddr, toAddr, body string) error
	DeleteMessageSearch(ctx context.Context, messageID string) error
	SearchMessages(ctx context.Context, userID, mailboxID, fromFilter, toFilter, subjectFilter, ftsQuery string, limit int, options ...MessageSearchOptions) ([]SearchHit, error)
	MatchMailboxMessageBodies(ctx context.Context, mailboxID, phrase string) (map[string]struct{}, error)
	MoveMessage(ctx context.Context, messageID, dstMailboxID string, actor ...string) (*Message, error)
	MoveMessageContent(ctx context.Context, before *Message, dstMailboxID, filePath string, size int64, archived bool) (*Message, error)
	DeleteMessage(ctx context.Context, messageID string) error
	DisposeMessages(ctx context.Context, userID string, ids []string, destinationID string, principal ...string) ([]*Message, error)
	ExpungeMailbox(ctx context.Context, mailboxID string) ([]*Message, error)

	GetVacation(ctx context.Context, userID string) (VacationSettings, error)
	SaveVacation(ctx context.Context, userID string, settings VacationSettings) error
	CommitVacationReply(ctx context.Context, userID, revision string, reply OutboundItem, build func() (*Message, error)) (*Message, error)

	GetInboxRules(ctx context.Context, userID string) (InboxRuleSet, error)
	SaveInboxRules(ctx context.Context, userID string, previous int64, rulesJSON, script string) error
	ListSieveScripts(ctx context.Context, userID string) ([]*SieveScript, error)
	GetSieveScript(ctx context.Context, userID, name string) (*SieveScript, error)
	GetActiveSieveScript(ctx context.Context, userID string) (*SieveScript, error)
	PutSieveScript(ctx context.Context, userID, name, script string) (*SieveScript, error)
	DeleteSieveScript(ctx context.Context, userID, name string) error
	SetActiveSieveScript(ctx context.Context, userID, name string) error

	GetUserMFA(ctx context.Context, userID string) (*UserMFA, error)
	UpsertUserMFA(ctx context.Context, m *UserMFA) error
	AppendUserNotification(ctx context.Context, user string, event *UserNotification, pushPayload string) error
	ListUserNotifications(ctx context.Context, user string, after int64, limit int) ([]UserNotification, error)
	CreateOIDCState(ctx context.Context, token, domain string, expires time.Time) error
	ConsumeOIDCState(ctx context.Context, token string) (string, error)
	RotateOAuthToken(ctx context.Context, previous string, next *OAuthToken) error
	ConsumeMFAChallenge(ctx context.Context, token, userID string) error
	ConsumeWebAuthnSession(ctx context.Context, id, kind, userID string) error
	ConsumeMFABackupCode(ctx context.Context, previous *UserMFA, remaining string) error
	CreateOAuthToken(ctx context.Context, t *OAuthToken) (*OAuthToken, error)
	OAuthSessionActive(ctx context.Context, id, userID string) (bool, error)
	GetOAuthTokenByAccess(ctx context.Context, accessToken string) (*OAuthToken, error)
	GetOAuthTokenByRefresh(ctx context.Context, refreshToken string) (*OAuthToken, error)
	DeleteOAuthToken(ctx context.Context, id string) error
	DeleteOAuthTokensByUser(ctx context.Context, userID string) error
	CreateMFAChallenge(ctx context.Context, c *MFAChallenge) error
	GetMFAChallenge(ctx context.Context, token string) (*MFAChallenge, error)
	DeleteMFAChallenge(ctx context.Context, token string) error

	EnsureCalendar(ctx context.Context, userID, name, displayName string) (*Calendar, error)
	CreateCalendar(ctx context.Context, c *Calendar) (*Calendar, error)
	UpdateCalendar(ctx context.Context, c *Calendar) error
	GetPublicCalendar(ctx context.Context, token string) (*Calendar, error)
	ListCalendars(ctx context.Context, userID string) ([]*Calendar, error)
	GetCalendarByName(ctx context.Context, userID, name string) (*Calendar, error)
	GetCalendarByID(ctx context.Context, userID, id string) (*Calendar, error)
	DeleteCalendar(ctx context.Context, userID, name string) error
	ListCalendarObjects(ctx context.Context, calendarID string) ([]*CalendarObject, error)
	ListOwnAgendaCandidates(ctx context.Context, userID string, from, to time.Time, limit int) ([]AgendaCandidate, error)
	CalendarChatSubscribers(ctx context.Context, after string, limit int) ([]string, error)
	GetCalendarObject(ctx context.Context, calendarID, hrefName string) (*CalendarObject, error)
	GetCalendarObjectByID(ctx context.Context, id string) (*CalendarObject, error)
	GetCalendarObjectByUID(ctx context.Context, calendarID, uid string) (*CalendarObject, error)
	MoveCalendarObject(ctx context.Context, userID, id, source, destination string) (*CalendarObject, error)
	UpsertCalendarObject(ctx context.Context, o *CalendarObject) (*CalendarObject, error)
	SaveCalendarObjectWithMail(ctx context.Context, o *CalendarObject, mails []CalendarMail) (*CalendarObject, error)
	SaveCalendarMeeting(ctx context.Context, actorID string, o *CalendarObject) (*CalendarObject, error)
	GetCalendarVideoMeeting(context.Context, string) (CalendarVideoMeeting, error)
	ListCalendarVideoMeetings(context.Context, *User) ([]CalendarVideoMeeting, error)
	SaveCalendarClientObject(ctx context.Context, actorID string, o *CalendarObject) (*CalendarObject, error)
	DeleteCalendarMeeting(ctx context.Context, actorID string, o *CalendarObject) error
	DeleteCalendarObjectWithMail(ctx context.Context, o *CalendarObject, mails []CalendarMail) error
	ListCalendarSchedulingInbox(ctx context.Context, userID string) ([]CalendarSchedulingMessage, error)
	DeleteCalendarSchedulingMessage(ctx context.Context, userID, id, etag string) error
	ClaimCalendarDelivery(ctx context.Context) (*CalendarDelivery, error)
	RetryCalendarDelivery(ctx context.Context, job *CalendarDelivery, cause string) error
	CommitCalendarDelivery(ctx context.Context, job *CalendarDelivery, message *Message) error
	CompleteCalendarDelivery(ctx context.Context, job *CalendarDelivery) error
	DeleteCalendarObject(ctx context.Context, calendarID, hrefName string) error
	UpsertCalendarInvite(ctx context.Context, inv *CalendarInvite) (*CalendarInvite, error)
	CalendarHistoryJobs(context.Context) (map[string]string, error)
	CalendarHistoryPage(ctx context.Context, userID, after string, limit int) ([]Message, error)
	ImportCalendarHistory(ctx context.Context, userID string, raw []byte, owner *BackgroundOwner) (bool, error)
	ImportCalendarMail(ctx context.Context, userID string, raw []byte) (bool, error)
	CalendarMailPage(ctx context.Context, userID, after string, limit int) ([]Message, error)
	GetCalendarInvite(ctx context.Context, id string) (*CalendarInvite, error)
	ListCalendarInvitesForUser(ctx context.Context, userID string, pendingOnly bool) ([]*CalendarInvite, error)
	ListCalendarInvitesByEventUID(ctx context.Context, eventUID string) ([]*CalendarInvite, error)
	UpdateCalendarInvitePartStat(ctx context.Context, id, partstat string, proposedStart, proposedEnd *time.Time) error
	RespondCalendarInvite(ctx context.Context, userID, inviteID, status, etag string, sendMail bool, comment string) (*CalendarInvite, error)
	ReplyCalendarInvite(ctx context.Context, userID, inviteID, status string, proposedStart, proposedEnd *time.Time, etag string, comment ...string) (*CalendarInvite, error)
	ReplyCalendarOccurrence(ctx context.Context, userID, inviteID, rid, status, etag string, sendMail bool, comment string) (*CalendarInvite, error)
	ProposeCalendarOccurrence(ctx context.Context, userID, inviteID, rid, etag string, start, end time.Time, comment string) (*CalendarInvite, error)
	GetCalendarOccurrenceProposal(ctx context.Context, inviteID, rid string) (*CalendarOccurrenceProposal, error)
	ListCalendarOccurrenceProposals(ctx context.Context, userID string) ([]*CalendarOccurrenceProposal, error)
	DecideCalendarOccurrenceProposal(ctx context.Context, userID, inviteID, objectID, rid, revision, etag string, accept bool) (*CalendarOccurrenceProposal, error)
	ListCalendarProposals(ctx context.Context, userID string) ([]*CalendarProposal, error)
	FreeBusyForUserExceptMeeting(ctx context.Context, userID string, from, to time.Time, uid, organizerEmail string) ([]BusyInterval, error)
	DecideCalendarProposal(ctx context.Context, userID, inviteID, objectID, revision, etag string, accept bool) (*CalendarProposal, error)
	ChangeCalendarOccurrence(ctx context.Context, userID, objectID, etag, rid string, change calutil.OccurrenceChange) (*CalendarObject, error)
	ChangeCalendarOccurrences(ctx context.Context, userID, objectID, etag string, edits []CalendarOccurrenceEdit) (*CalendarObject, error)
	ChangeCalendarRecurrence(ctx context.Context, userID, objectID, etag string, rule calutil.RecurrenceRule) (*CalendarObject, error)
	FreeBusyForUserExceptOccurrence(ctx context.Context, userID string, from, to time.Time, uid, organizerEmail, rid string) ([]BusyInterval, error)
	FreeBusyForUser(ctx context.Context, userID string, from, to time.Time) ([]BusyInterval, error)

	EnsureAddressBook(ctx context.Context, userID, name, displayName string) (*AddressBook, error)
	CreateAddressBook(ctx context.Context, ab *AddressBook) (*AddressBook, error)
	ListAddressBooks(ctx context.Context, userID string) ([]*AddressBook, error)
	GetAddressBookByName(ctx context.Context, userID, name string) (*AddressBook, error)
	GetAddressBookByID(ctx context.Context, userID, id string) (*AddressBook, error)
	DeleteAddressBook(ctx context.Context, userID, name string) error
	ListAddressObjects(ctx context.Context, addressBookID string) ([]*AddressObject, error)
	GetAddressObject(ctx context.Context, addressBookID, hrefName string) (*AddressObject, error)
	GetAddressObjectByID(ctx context.Context, id string) (*AddressObject, error)
	UpsertAddressObject(ctx context.Context, o *AddressObject) (*AddressObject, error)
	DeleteAddressObject(ctx context.Context, addressBookID, hrefName string) error
	EnsureDAVDefaults(ctx context.Context, userID string) error

	EnsureNoteDefaults(ctx context.Context, userID string) error
	EnsureNoteFolder(ctx context.Context, userID, name, displayName string) (*NoteFolder, error)
	CreateNoteFolder(ctx context.Context, f *NoteFolder) (*NoteFolder, error)
	ListNoteFolders(ctx context.Context, userID string) ([]*NoteFolder, error)
	ListNoteFoldersForUser(ctx context.Context, userID string) ([]*NoteFolder, error)
	ListSharedNoteFolders(ctx context.Context, userID string) ([]*NoteFolder, error)
	GetNoteFolderByName(ctx context.Context, userID, name string) (*NoteFolder, error)
	GetNoteFolderByID(ctx context.Context, userID, id string) (*NoteFolder, error)
	GetNoteFolder(ctx context.Context, id string) (*NoteFolder, error)
	UpdateNoteFolder(ctx context.Context, f *NoteFolder) error
	DeleteNoteFolder(ctx context.Context, userID, id string) error
	CreateNoteItem(ctx context.Context, n *NoteItem) (*NoteItem, error)
	UpdateNoteItem(ctx context.Context, n *NoteItem) error
	ListNoteVersions(ctx context.Context, noteID string) ([]NoteVersion, error)
	GetNoteVersion(ctx context.Context, noteID, versionID string) (*NoteVersion, error)
	GetNoteItem(ctx context.Context, userID, id string) (*NoteItem, error)
	GetNoteItemByID(ctx context.Context, id string) (*NoteItem, error)
	ListNoteItems(ctx context.Context, userID, folderID string, includeArchived bool) ([]*NoteItem, error)
	ListNoteItemsInFolder(ctx context.Context, folderID string, includeArchived bool) ([]*NoteItem, error)
	ListSharedNoteItems(ctx context.Context, userID string) ([]*NoteItem, error)
	DeleteNoteItem(ctx context.Context, userID, id string) error
	DeleteNoteItemByID(ctx context.Context, id string) error
	DeleteNoteItemIfMatch(ctx context.Context, id, etag string) error
	CreateNoteAttachment(ctx context.Context, a *NoteAttachment) (*NoteAttachment, error)
	GetNoteAttachment(ctx context.Context, id string) (*NoteAttachment, error)
	ListNoteAttachments(ctx context.Context, noteID string) ([]*NoteAttachment, error)
	DeleteNoteAttachment(ctx context.Context, id string) error
	SetNoteFolderACL(ctx context.Context, folderID, granteeUserID, rights string) error
	DeleteNoteFolderACL(ctx context.Context, folderID, granteeUserID string) error
	ListNoteFolderACL(ctx context.Context, folderID string) ([]*NoteFolderACLEntry, error)
	SetNoteACL(ctx context.Context, noteID, granteeUserID, rights string) error
	DeleteNoteACL(ctx context.Context, noteID, granteeUserID string) error
	ListNoteACL(ctx context.Context, noteID string) ([]*NoteACLEntry, error)
	NoteFolderRightsForUser(ctx context.Context, folderID, userID string) (string, error)
	NoteRightsForUser(ctx context.Context, noteID, userID string) (string, error)

	FlowSyncOverview(ctx context.Context, userID string) (FlowSyncOverview, error)
	ListEWSRecoveryFolders(ctx context.Context, userID string) ([]EWSRecoveryFolder, error)
	ScheduleEWSFolderRecovery(ctx context.Context, userID, folderID string) (time.Time, error)
	WriteFlowDiagnostics(ctx context.Context, events []FlowDiagnostic, started time.Time) error
	ReadFlowDiagnostics(ctx context.Context, userID string, since time.Time) ([]FlowDiagnostic, error)
	PurgeFlowDiagnostics(ctx context.Context, before time.Time) error
	ListFlowSyncDevices(ctx context.Context) ([]*FlowSyncDevice, error)
	TouchFlowSyncDevice(ctx context.Context, id, address, agent, version string, provisioned bool) error
	SetFlowSyncDeviceControl(ctx context.Context, id string, blocked bool, wipe string) error
	RetireFlowSyncDevice(ctx context.Context, userID, id string) (int64, error)
	RestoreFlowSyncDevice(ctx context.Context, userID, id string) error
	EnsureFlowSyncDevice(ctx context.Context, userID, deviceID, deviceType string) (*FlowSyncDevice, error)
	SetFlowSyncPolicyKey(ctx context.Context, deviceRowID, policyKey string) error
	GetFlowSyncState(ctx context.Context, userID, clientID, collectionID string) (string, error)
	PutFlowSyncState(ctx context.Context, userID, clientID, collectionID, state string) error
	GetFlowSyncSyncKey(ctx context.Context, deviceRowID, collectionID string) (string, error)
	SetFlowSyncSyncKey(ctx context.Context, deviceRowID, collectionID, syncKey string) error
	CreateEWSStream(ctx context.Context, user, id string, state []byte) error
	RestoreEWSStream(ctx context.Context, user, id string, fallbackState []byte) error
	ReadEWSStream(ctx context.Context, user, id string) (EWSStreamCheckpoint, error)
	AdvanceEWSStreams(ctx context.Context, user string, checkpoints []EWSStreamCheckpoint) (bool, error)
	DeleteEWSStream(ctx context.Context, user, id string) error

	CreateWebAuthnCredential(ctx context.Context, c *WebAuthnCredential) (*WebAuthnCredential, error)
	ListWebAuthnCredentials(ctx context.Context, userID string) ([]*WebAuthnCredential, error)
	GetWebAuthnCredential(ctx context.Context, id string) (*WebAuthnCredential, error)
	GetWebAuthnCredentialByCredID(ctx context.Context, credentialID string) (*WebAuthnCredential, error)
	UpdateWebAuthnCredential(ctx context.Context, c *WebAuthnCredential) error
	DeleteWebAuthnCredential(ctx context.Context, userID, id string) error
	CountWebAuthnCredentials(ctx context.Context, userID string) (int, error)
	CreateWebAuthnSession(ctx context.Context, sess *WebAuthnSession) (*WebAuthnSession, error)
	GetWebAuthnSession(ctx context.Context, id string) (*WebAuthnSession, error)
	DeleteWebAuthnSession(ctx context.Context, id string) error

	QueueScheduledMail(context.Context, ScheduledMail, []ScheduledMailTarget, []byte) (string, error)
	GetScheduledMail(ctx context.Context, id string) (ScheduledMail, error)
	ListScheduledMail(ctx context.Context, user string) ([]ScheduledMail, error)
	CancelScheduledMail(ctx context.Context, user, id string) error
	SnoozeMail(ctx context.Context, user, message, folder string, until time.Time) error
	SnoozedUntil(ctx context.Context, user, message, folder string) (time.Time, error)
	WakeSnoozedMail(ctx context.Context, user, message string) error
	WakeDueMail(context.Context, int) ([]WokenMail, error)

	EnqueueOutbound(ctx context.Context, item *OutboundItem) (*OutboundItem, error)
	ClaimOutboundDue(ctx context.Context, limit int) ([]*OutboundItem, error)
	RenewOutboundLease(context.Context, *OutboundItem) error
	AckOutbound(context.Context, *OutboundItem) error
	RetryOutbound(context.Context, *OutboundItem, int, time.Time, string) error
	FailOutbound(context.Context, *OutboundItem, []byte, string) error
	ListOutbound(ctx context.Context, limit int) ([]*OutboundItem, error)
	ListOutboundScoped(ctx context.Context, domains []string, limit, offset int) ([]*OutboundItem, int64, error)
	GetOutbound(ctx context.Context, id string) (*OutboundItem, error)
	RescheduleOutbound(ctx context.Context, id string, attempts int, nextAttempt time.Time, lastError string) error
	DeleteOutbound(ctx context.Context, id string) error
	CountOutbound(ctx context.Context) (int, error)

	AppendMailReportEvent(context.Context, string, string, string, int64) error
	ImportLegacyMailReports(context.Context) error
	ClaimMailReport(context.Context, string) (*MailReportJob, error)
	CommitMailReport(context.Context, *MailReportJob, string, []string, []byte) error
	UpsertDMARCAgg(ctx context.Context, row *DMARCAggRow) error
	ListDMARCAggByDay(ctx context.Context, day string) ([]*DMARCAggRow, error)
	DeleteDMARCAggByDay(ctx context.Context, day string) error
	ListDMARCAggDaysBefore(ctx context.Context, beforeDay string) ([]string, error)

	// GreylistTouch records/updates a triplet; allowed=false means defer (421).
	GreylistTouch(ctx context.Context, clientIP, envelopeFrom, rcpt string, delay time.Duration) (allowed bool, err error)
	DeleteExpiredGreylist(ctx context.Context, olderThan time.Time) (int64, error)

	ListAgentSchedules(context.Context, string, string) ([]AgentSchedule, error)
	DueAgentSchedules(context.Context, int64) ([]AgentSchedule, error)
	CreateAgentSchedule(context.Context, AgentSchedule) error
	UpdateAgentSchedule(context.Context, AgentSchedule) error
	DeleteAgentSchedule(context.Context, string, string, string) error
	DeleteAgentConversationSchedules(context.Context, string, string, string) error
	ClaimAgentSchedule(context.Context, AgentSchedule, string, int64, int64) (bool, error)
	AgentScheduleClaimActive(context.Context, string, string, int64) (bool, error)
	FinishAgentSchedule(context.Context, string, string, string, int64, int64, int64) error

	SaveAgentArtifacts(context.Context, []AgentArtifact) error
	GetAgentArtifact(context.Context, string, string, string, int64) (AgentArtifact, error)
	CleanupAgentArtifacts(context.Context, int64) error

	GetSetting(ctx context.Context, key string) (value string, ok bool, err error)
	SettingUpdatedAt(ctx context.Context, key string) (time.Time, error)
	ListSettings(ctx context.Context) (map[string]string, error)
	PutSetting(ctx context.Context, key, value string) error
	PutSettingIfAbsent(ctx context.Context, key, value string) (bool, error)
	CompareAndSwapSetting(ctx context.Context, key, previous, value string) (bool, error)

	// TryAcquireUserWriter grabs or renews a per-user maildir writer lease for nodeID.
	// acquired=false means another live node holds it (holder is that node_id).
	TryAcquireUserWriter(ctx context.Context, userID, nodeID string, ttl time.Duration) (acquired bool, holder string, err error)
	ReleaseUserWriter(ctx context.Context, userID, nodeID string) error

	ServerStats(ctx context.Context) (*ServerStats, error)
	TenantStats(ctx context.Context, tenantID string) (*TenantStats, error)

	InsertMailLog(ctx context.Context, e *MailLogEntry) error
	SearchMailLog(ctx context.Context, q MailLogQuery) ([]MailLogEntry, error)

	DB() *sql.DB
}

type Tenant struct {
	ID        string
	Name      string
	CreatedAt time.Time
}

type Domain struct {
	ID               string
	TenantID         string
	Name             string
	MigrationEnabled string // inherit | on | off
	CreatedAt        time.Time
}

type User struct {
	ID               string
	TenantID         string
	DomainID         string
	Email            string
	LocalPart        string
	DisplayName      string
	PasswordHash     string
	AuthSource       string // local | ldap | oidc
	QuotaBytes       int64
	Enabled          bool
	Roles            string // comma-separated: global_admin, domain_admin, …
	ServiceClassID   string
	MigrationEnabled string // inherit | on | off
	CreatedAt        time.Time
}

type DomainAdminBinding struct {
	UserID   string
	DomainID string
}

type FileShare struct {
	PasswordHash  string
	Rights        string
	ID            string
	UserID        string
	Path          string
	Token         string
	ExpiresAt     *time.Time
	MaxDownloads  int
	DownloadCount int
	CreatedAt     time.Time
}

type MailboxDelegate struct {
	EWSInboxPermission    string
	EWSCalendarPermission string
	EWSReceiveMeetings    bool
	OwnerID               string
	DelegateID            string
	CanManageMail         bool
	CanRead               bool
	CanSendAs             bool
	CanSendOnBehalf       bool
	CanReadCalendar       bool
	CanManageCalendar     bool
	CanRespondInvites     bool
}

type MailboxACLEntry struct {
	MailboxID     string
	GranteeUserID string
	Rights        string
}

type CalendarACLEntry struct {
	CalendarID    string
	GranteeUserID string
	Rights        string // read | write | freebusy
}

type ServiceClass struct {
	ID        string
	TenantID  string
	Name      string
	Config    string // JSON
	CreatedAt time.Time
}

type Alias struct {
	ID        string    `json:"id"`
	DomainID  string    `json:"domain_id"`
	UserID    string    `json:"user_id"`
	LocalPart string    `json:"local_part"`
	Email     string    `json:"email"`
	CreatedAt time.Time `json:"created_at"`
}

type Mailbox struct {
	EWSRecoveryNS int64 `json:"-"`
	ID            string
	UserID        string
	Name          string
	Path          string
	UIDNext       int64
	UIDValidity   int64
	CreatedAt     time.Time
}

type Message struct {
	ID           string
	MailboxID    string
	UID          int64
	Size         int64
	Flags        string
	InternalDate time.Time
	FilePath     string
	MessageID    string
	Subject      string
	FromAddr     string
	ToAddr       string
	DateHdr      string
	Archived     bool
	CreatedAt    time.Time
}

type SieveScript struct {
	ID        string
	UserID    string
	Name      string
	Script    string
	Active    bool
	CreatedAt time.Time
}

// OutboundItem is one queued remote delivery (one recipient).
type OutboundItem struct {
	LeaseToken   string `json:"-"`
	LeaseUntil   int64
	ID           string
	EnvelopeFrom string
	EnvelopeTo   string
	MessageID    string
	Data         []byte
	Attempts     int
	MaxAttempts  int
	NextAttempt  time.Time
	LastError    string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// DMARCAggRow is one aggregated DMARC feedback row for a calendar day (UTC).
type DMARCAggRow struct {
	ID             string
	Domain         string // organizational / policy domain (header From)
	Day            string // YYYY-MM-DD UTC
	SourceIP       string
	EnvelopeDomain string
	HeaderFrom     string
	SPFResult      string // pass|fail|none
	DKIMResult     string // pass|fail|none
	Disposition    string // none|quarantine|reject
	Policy         string // published p=
	RUA            string // comma-separated mailto URIs
	Count          int
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

type FileAccess struct {
	OwnerID   string `json:"owner_id"`
	Path      string `json:"path"`
	GranteeID string `json:"grantee_id"`
	Rights    string `json:"rights"`
}
