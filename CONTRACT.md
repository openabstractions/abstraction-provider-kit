# Provider kit contract

The provider kit holds the parts every local-engine provider shares: the
engine process it starts and supervises, the typed refusal of a load, the
model files it proves where they lie, and the operation table of
`abstraction.inference/video@1`. A
provider composes them with the resource kit's `holder` and `gpufault`; the
kit carries no engine of its own and no provider's vocabulary beyond the
words below.

Binds: [inference.thrift](https://github.com/openabstractions/abstraction-inference/blob/main/inference.thrift)

The conventions every OA contract carries are stated once in [CONVENTIONS.md](https://github.com/openabstractions/abstractions/blob/main/idl/CONVENTIONS.md); a rule here that applies one cites its `CONV-` id.

## [KIT-P1] One owned engine process

`engineproc.Start` MUST start an engine only from the environment its caller
built; an empty environment is refused and nothing is inherited. On Windows
the engine MUST be assigned to a job with kill-on-close before its code runs,
with the caller's per-process memory limit, and its exit MUST read as ended
only once every process of the job is confirmed gone. On Linux and macOS
the engine starts under `supervision.Start` in a process group whose keeper
ends it when the provider ends (facade FAC-P6); its exit reads as ended once
the group is confirmed empty, and a memory limit is refused by name.
`Spec.Inherit` passes the engine channel's descriptors at their own numbers,
and `ABSTRACTION_ENGINE=oa-engine:<read>,<write>` names them.

## [KIT-P2] The engine's log

An engine's output MUST reach the logging service only as records of the
provider that launched it, one per line, the line under the `output.private`
key (logging LOG-P12). It carries prompts and request bodies and MUST NOT
reach a caller. The provider keeps no engine output file.

## [KIT-P3] One exit record per end

Every end of an engine MUST produce one exit record naming the engine, the
model it was started for, its process id and what its supervisor saw: the
code or signal, the run time, the memory peaks and whether the job's limit
refused an allocation. The record goes to the provider's exit hook after the
engine's last output record.

## [KIT-P4] The device-lost line

A provider that listens for an engine's own device-lost line reads it on the
engine's output and binds it to the process that printed it. The line counts
as a lost device only once that engine exits or fails its own readiness
twice within `DeviceLostConfirm`; it is then reported to the provider's GPU
fault handling (resource CONTRACT.md RES-G1).

## [KIT-P5] The engine as a holder component

`engineproc.Owned` is a `holder.Owned`: its readiness is the engine's own
probe within the provider's budget, then the engine's socket rule (inference
INF-EL2). For an engine the kernel denies the network (KIT-P7) the rule is
read once at readiness, a diagnostic: tables it could not read
(`enginelaunch.ErrSocketsUnread`) go to the provider's report, and a socket
it finds refuses readiness. Any other engine is sampled: the rule refuses at
readiness and is checked again every watch interval while the engine runs,
a broken rule stops this engine by its own process, and the report names
`Owned.Sampled`, the recorded reason it runs without the deny. A server on
the engine's socket outside its tree refuses readiness with `engine:peer`.
A probe whose every connect for `UnreachableFor` (3 s) failed with an
error a starting engine never gives (enginehttp `ErrEngineUnreachable`, inference
INF-EL2) refuses readiness with `engine:unreachable`, naming the system
error, instead of waiting out the provider's budget.

## [KIT-P7] The kernel denies an engine the network

An engine started with `Spec.DenyNetwork`, or in an AppContainer, runs where
the kernel refuses every network socket it or a child opens, and
`Process.NetworkDenied` reports it:

- **Windows:** the engine's AppContainer, which has no network capability
  (KIT-S1). A TCP connect or UDP send fails in the call; a TCP listener the
  engine opens answers nobody outside the container, whose loopback isolation
  drops every connect to it. `DenyNetwork` without `Container` is refused.
- **Linux:** its own user and network namespace. The network namespace holds
  a loopback interface that is down and no other interface: a connect fails
  in the call, and a TCP listener the engine opens binds a loopback no other
  namespace shares, so nothing reaches it. The user namespace maps this
  account's user and group ids onto themselves alone, and the engine keeps
  its supplementary groups, the ones `/dev/dri` and `/dev/kfd` admit.
- **macOS:** `sandbox-exec` with a profile that allows everything but
  `network*`, and allows `network*` on AF_UNIX sockets: a connect and a TCP
  bind fail in the call (`EPERM`).

AF_UNIX path sockets and handles the engine inherits cross the deny.
`engineproc` passes the deny to supervision as `Options.DenyNetwork`
(facade FAC-P6), and `engineproc.ErrNetworkDeny` is
`supervision.ErrNetworkDeny`. A
kernel that refuses the deny fails the start with `ErrNetworkDeny`; the
engine never starts without it instead. A provider that starts an engine
without the deny records why, in its log and in `Owned.Sampled`, and keeps
the sampled socket rule (KIT-P5). A `loopback` engine keeps it until design
C's machine service installs the Windows Filtering Platform filter keyed to
its box SID (ruling 49.3); that service does not exist yet. On Linux and
macOS the deny covers sockets on the network alone: AF_UNIX path sockets
(the session bus, systemd-resolved, a docker socket) and, on macOS, mach
services still reach programs outside it. No engine is pinned there today;
a provider pins one only after closing those paths (a mount namespace or
Landlock on Linux, an allowlist of mach services on macOS). Tests:
`TestTheKernelDeniesAnEngineTheNetwork` (Linux, macOS),
`TestContainedEngineBoundaries` (Windows),
`TestOwnedReadsADeniedEnginesSocketsOnceAtReadiness`.

## [KIT-P6] A stop targets one process

A stop MUST end only the process tree the provider started and report it
stopped only once that tree's exit is confirmed.

## The engine's sandbox

`sandbox` runs an engine OA launches inside a Windows AppContainer with no
network capability (research/engine-sandbox/REPORT.md). The container is the
engine's network containment: it reaches no TCP, DNS or UDP, its children
included, and needs no administrator. Process creation inside it is the
facade's (`supervision.Options.Container`, FAC-P3); this package owns what
the container is given, for every provider whose engine runs contained.

## [KIT-S1] One profile per engine kind

An engine kind's profile is `oa.engine.<provider>.<kind>`, with `.<label>`
after it for a second installation of the same kind; each part is lower-case
letters, digits and hyphens, and the name is at most 64 characters. The
container has no network capability: no `internetClient`,
`internetClientServer` or `privateNetworkClientServer`, and an engine's
container carries no capability at all (FAC-P3). LPAC, which also refuses `socket()` itself, is
not used: an engine whose libraries import asyncio, as PyTorch's do, cannot
start there.

## [KIT-S2] Grants are applied once, at install or update, and recorded first

`Begin` takes the sandbox's lock alone, records the phase `installing` in
the manifest before anything else, and creates the profile or adopts the one
a stopped install left. `Setup.Grant` refuses a path that is not absolute,
not local (identity `LocalPath`), absent, or has a link or junction in any
component. The manifest binds the profile to its derived SID and records
each grant's file identity. ACL reads and writes use the checked file handle,
not a fresh path lookup; a changed identity refuses before mutation. A path
with a pre-existing ACE for that SID is refused because removal could not
restore it. A path new to the manifest is recorded with the SDDL of its access list before the
grant, then granted: read and execute (`rx`), read and execute plus
`FILE_WRITE_ATTRIBUTES` (`rxa`), or modify (`rwd`), inherited by what a folder
holds. `rxa` is a TEMPORARY EXCEPTION (KIT-S7): Bun 1.3.14's module loader
opens each module it imports with `FILE_WRITE_ATTRIBUTES`, so a JavaScript
package imported inside the container needs it. A path already recorded is granted again, so files an
update put in a granted folder carry the grant; its snapshot stays the first
install's, and a grant only widens. `Commit` records the phase `ready`. A
launch never grants.

A file below a `rwd` or `rxa` grant that has more than one name (a hard
link) shares its access list with its other names, which may lie outside
the grant, in a package cache or OA's job store. It is given `rx` alone, its
earlier entries for the container replaced, so the container reads it and
never changes it. The link count is read when the grant applies: a second
name made later, outside the box, shares the entry until the grant is
revoked.

A link below a folder grant is granted and revoked as itself and never
followed. A link is a reparse point whose tag is a name surrogate: a
symbolic link, a junction, a volume mount point. It may be one the person
made, such as the junctions in a pnpm project's `node_modules`, or one the
container made in a folder it may change. Its own access list is read and
written through a handle opened on the link (`FILE_FLAG_OPEN_REPARSE_POINT`),
every folder above it within the grant is a plain folder, and its own file
identity binds the edit. The walk does not descend into it, so the folder or
file it names receives nothing from the grant and loses nothing at the
revoke. Every other reparse point (a cloud placeholder, a deduplicated file,
a third party's tag, an AF_UNIX socket) is the object itself, whatever mode
Go reports for it: the walk lists each folder through a handle opened on the
folder itself and reads each object's identity from its own handle, so a
folder carrying a tag no filter handles is entered and restored like any
other. Every object below the grant is opened by its literal name (the `\\?\`
form): a name Win32 would rewrite on a plain path, such as `x.`, `x `, `...`
or `NUL`, which a box can make, is that object, and a path past 260 characters
is reached whatever the machine's long-path setting. The strict local-path
check applies to the grant itself; below it, the drive is checked and a data
stream refused. Windows lets a boxed program put such a tag only on an empty folder
and lets nothing into the folder afterwards, made or moved there (measured).
A link cannot extend a grant beyond the granted tree, and no reparse point
made after the grant can stop a later revoke or install.

Other sandboxes of the account edit the same objects: two boxes given one
folder, a box whose grant lies in another's, two launches granted one store
file. Each object of a grant or a revoke is edited under its edit lock
(KIT-S7), one lock at a time: its list is read again under the lock, only
this container's entries change, and the list is written and read back
before the lock is let go. An entry of another app container that was
written or taken away since the capture stays as it was left. Windows
rewrites a list in the protected explicit form, every entry kept, when an
inheritable entry of its deprecated parent changes, one whose list lacks the
auto-inherited flag; such a list gets its captured form back. Any other
change since the capture refuses a grant; a revoke keeps it and names the
path in `Removal.Changed`. The waits for the locks of one grant, one live
revoke or one removal end as KIT-S7 says. A wait that ends returns `ErrBusy`
with that object unwritten; the captured edit stays in the manifest, and the
next `Setup` or `Remove` finishes it. Tests:
`TestConcurrentTreeEditsKeepEachOthersEntries`,
`TestARevokedModifyEntryStaysRevoked`,
`TestATreeEditKeepsAnotherSandboxsEntryAndRefusesOtherChanges`,
`TestABusyTreeEditEndsAndIsFinishedLater`, `TestReshapedKeepsTheCapturedForm`.

## [KIT-S3] A launch checks the sandbox and holds it

`Prepare` refuses a launch with a reason: `ErrBusy` while Setup holds the
lock or the phase is not `ready`; `ErrNotInstalled` without a manifest, or
when the profile is missing or has another SID; `ErrNotGranted` when a
recorded grant is no longer on its path, when a path the launch needs lies
at or below no grant that covers its access (identity `SameFile` and
`Within`), or when that path's own access list does not carry the grant, as
a file moved into a granted folder after Setup does not. A prepared launch
holds the lock shared until its engine has ended, so Setup cannot change
the sandbox under a running engine (`ErrInUse`), and two engines of one kind
run in it at once. The engine starts with `engineproc.Spec.Container`; a
stop mid-launch ends its contained tree and leaves the sandbox as Setup left
it. Once installed, the check and the contained start add 14 ms to a launch
on the owner's machine (`TestContainedLaunchCost`: a 2.4 ms check and a
12 ms longer start, medians of seven); the target is under a second.

## [KIT-S4] Removal restores every access list and deletes the profile

`Remove` first validates the manifest's paths, identity, profile/SID pair and
saved access lists, then takes the lock alone and revalidates. It records the phase `removing`, revokes every
entry for the container on each recorded path, applied or not, including
nested grants in either order. After all revokes, it compares each
access list with its snapshot (`Removal.Changed` names a list someone else
changed since), confirms no path at or below a recorded one still names the
container, deletes the profile, and deletes the manifest and its lock. A link
or junction below a recorded path is revoked and confirmed by its own access
list, as KIT-S2 grants it. It refuses while an engine runs (`ErrInUse`).
A recorded grant path that has disappeared is unresolved: a rename could
have moved its original ACE outside the recorded tree. Removal retains the
manifest and profile until that path is restored for checked revocation.

## [KIT-S5] A stopped install is found and removed

An install stopped after any step, as a crash stops it, leaves the phase
`installing`, which refuses every launch, and a manifest naming every path it
touched, so `Remove` takes it all back. `Profiles(prefix)` lists the profiles
the system records for this account, a left one included.

A grant may name one file; it applies to that file alone and its removal
restores that file's access list (`TestAFileGrantIsAppliedCheckedAndRemoved`).

## [KIT-S6] Files outside the grants are lent, never granted by a launch

A provider gives a contained engine a file it may not open by path, such as a
model the person adopted in place, by `engineproc.Process.Lend`: a read-only
handle duplicated into the running engine (facade FAC-P4), which reads the
bytes through it and cannot write them. An engine that reads a file only by
path, such as llama-server's model and projector, gets a sandbox of its own
for that launch set, made by Setup's rules (KIT-S2) at the set's first
launch from the files the provider resolved in its own declaration
(modelhost MODELHOST-L7); a path a caller names is never granted. Outside
Windows every call of `sandbox` is refused (`ErrUnsupported`) and
`engineproc.Start` refuses a container.

## [KIT-S7] Ancestors get attributes, never contents

A program that resolves its folder by lstat-ing every ancestor from the drive
root needs `SYNCHRONIZE` and `FILE_READ_ATTRIBUTES` on each ancestor itself,
as a non-inherited entry; a grant on the parent does not give it.
`Setup.GrantAncestorAttributes`, called after every `Grant`, takes each folder
above a granted path that no folder grant covers, once by file identity. A
folder the container already reaches (its own SID, ALL APPLICATION PACKAGES or
a capability the caller names to `GrantAncestorAttributes`) is left alone. A folder whose access
list this account controls, as owner or by its own entry with `WRITE_DAC`, is
recorded in the manifest with its snapshot, access `sa`, before it gets one
allowed entry with no inheritance flag, placed after the explicit entries.
Any other folder, such as a drive root or the profiles folder, is reported as
unreached and left alone. Every Attributes read and write goes through one
handle bound to the recorded file identity and `SetKernelObjectSecurity`,
which changes that object alone, keeping the list's protected and
auto-inherited flags; `SetSecurityInfo`, `SetNamedSecurityInfo` and icacls
re-propagate inheritance below the folder and are never used for it.
Every sandbox of the account shares these folders. Each edit reads the
list, changes its own entries, writes it and reads it back while it holds
the folder's edit lock: a mutex named by the folder's file identity in a
private namespace whose boundary is the account's SID at medium integrity.
Another account, a low-integrity process and an app container can neither
create nor open it. An edit holds one lock at a time. The edits of one
grant or one removal, ancestor and tree edits alike (KIT-S2), wait for their
locks until one deadline 10 seconds after it starts, or one second after a
wait starts when that is later, and an edit whose wait ends writes nothing
and returns `ErrBusy`. A holder that exits passes the lock on. The locks serialize the
account's own processes: a folder another account also controls is edited
by that account under its own locks, and an OA copy earlier than the locks
takes none. A medium-integrity process of the account, which may rewrite
the list itself, can hold a lock until each wait ends.
`Prepare` checks the entry, and `Remove` takes it back the same way, after a
crash too, and compares the folder's own list with its snapshot.

**The root entry is one declared app's (ruling 49 item 1).** The system
drive's root and the profiles folder (`AttributeRoots`) are controlled by an
administrator alone. A box whose declaration carries the
`ancestor-attributes` widening (KIT-B3) carries its app's capability, the
facade's `supervision.AppCapabilitySID(app)`, which Windows derives from the
name `openabstractions.app.<app>`; every other container carries none
(FAC-P3).
The per-machine install gives each declared app's capability the same
Attributes entry on both folders (`GrantRootAttributes`), and its removal
takes exactly those entries back by SID, rights and flags
(`RevokeRootAttributes`). `roots_windows.go` is the one writer of these
entries: serve's `host sandbox-roots` and the installer reach it through
those two functions, and `scripts/sandbox_capability_sites.py` refuses any
other file than these two and the facade's `supervision/process.go` that
names an app capability's name or the capability every container carried
before 0.9.0. Both functions refuse a token without administrator rights
before they make or write anything. A machine record, `roots.json` in the
machine sandbox folder (KIT-S9), lists each capability whose entry an install
wrote; `GrantRootAttributes` records the SIDs before it writes any entry.
`GrantRootAttributes` first takes back the entry of every capability the
record lists and no declaration names, and the entry of the capability every
container carried before 0.9.0. A record that cannot be read is replaced,
and every exact root entry of a derived capability on either folder counts as
recorded. A revoke that fails returns an error naming the folder and the SID,
and the record keeps that SID, so the next install removes the entry.
`GrantRootAttributesKeeping` does the same for its first list and leaves each
capability of its second list on the folders that hold its entry, on no other
folder, and in the record. Removing the root entry altogether, once the upstream
fixes are released and pinned, stays in 0.10.0. Tests:
`TestRootAttributesOnAFolder`,
`TestRootEntriesFollowTheDeclarationsAndRepairAFailedRevoke`,
`TestABoxReadsARootOnlyThroughItsDeclaredCapability` (a contained start
reads a stand-in root through its declared capability; without it, or with
a fresh capability, it reads neither the stand-in nor the system drive's
root nor the profiles folder).

The fixed OpenCode profile retires: the first workspace box of OpenCode
removes it (KIT-S5). Its removal restores every access list the profile's
manifest recorded and deletes the profile, and the runtime admits it on no
endpoint (box admission ruling of 2026-11-23, §1). Test (serve):
`TestOpenCodeRunsInItsWorkspaceBoxAndGetsASecondFolderLive`.

Tests: `TestAncestorAttributesWithAFakeWriter`,
`TestReadExecuteAttributesAccess`, `TestReadExecuteAttributesGrantWithAFakeWriter`,
`TestAncestorAttributesStoppedInstall`,
`TestAncestorAttributesRefuseAForeignEntry`, `TestAttributeEntryText`,
`TestAttributeJudgements`, `TestAncestorAttributesOnARealTree` (a stale
sibling stays stale under the non-propagating writer and is rewritten by
`SetSecurityInfo`), `TestRootAttributesOnAFolder`,
`TestConcurrentLiveGrantsKeepEachOthersAncestorEntries`,
`TestALowIntegrityProcessCannotHoldAnEditLock`,
`TestAnEditLockWaitsForItsHolderAndEnds`,
`TestAnEditLockOfAnExitedHolderPassesOn`.

Tests: `TestProfileName`, `TestInstallLaunchRemove`,
`TestAnUpdateGrantsWhatItMovedIn`, `TestSetupAndLaunchesExcludeEachOther`,
`TestAStoppedInstallIsRemoved`, `TestAMissingGrantOrProfileRefusesTheLaunch`,
`TestAGrantRefusesALink`, `TestAGrantTreeNeverFollowsALink`,
`TestALinkSwappedIntoACapturedTreeIsRefused`, `TestOddNamesBelowAGrantAreRestored`,
`TestContainedEngineBoundaries` (nothing the
engine or its child sends reaches the test's loopback TCP listener or UDP
receiver; with `OA_PROVIDER_KIT_OUTSIDE_ADDRESS` naming an address off the
machine, TCP to it, DNS and UDP are blocked too; the state folder written, Documents and an
ungranted file denied, an OA pipe that admits the container answers, a lent
handle reads and does not write), `TestContainedLaunchCost`,
`TestAStopMidLaunchLeavesTheSandboxWhole`.

## [KIT-S9] Every account's sandboxes are recorded for the machine's removal

On a per-machine install the machine sandbox folder,
`%ProgramData%\abstraction\sandbox`, holds the machine-level records of OA's
sandboxes. `GrantRootAttributes` creates it with an access list that gives
SYSTEM and Administrators control and Users read, and its `accounts` folder,
in which Users may only create a folder, which its creator owns and controls
alone. Its parent, which the installer's upgrade records share, is refused
when something other than SYSTEM or Administrators owns it. A sandbox or
accounts folder another account made, or a link in its place, is moved aside
to `<name>.untrusted-<time>` and made again, and so is every entry of the
accounts folder whose owner is not the account its name starts with; one
that account keeps from being renamed stays, with a line in the `notes`
that `GrantRootAttributes` and `RevokeRootAttributes` return (the
installer's program records each in `installer-actions.txt`), and fails no
install. `Begin`, before it changes
anything, lists its manifest in `accounts\<account SID>\manifests.json`,
which only that account writes; a manifest that no longer exists leaves the
list. When another account made a folder of that name first, the record
lives under the next of `<account SID>.1` to `.8` the account owns; with
every name taken, `Begin` writes one line to standard error and goes on
unrecorded, and the next install moves those folders aside. With no
`accounts` folder, a per-user install's case, or one that SYSTEM or
Administrators do not own, `Begin` records nothing.

`SweepAccounts`, which an elevated removal of OA runs, reads every account's
list, naming an account by its folder's owner. For each listed manifest it
derives the container SID from the manifest's profile name, which must be an
OA profile's, and removes every entry naming that SID, explicit or
inherited, from each recorded path, each captured tree object and everything
below a folder grant. It follows no link, adds no entry, restores no
snapshot and propagates nothing, so a forged list or manifest only takes
access away from an OA sandbox. It enables the backup and restore privileges
its token holds. Input an account controls that the sweep cannot use is
skipped and named, and stops nothing: a folder whose owner is not the
account it is named for, a record or manifest that cannot be read or is not
one, a manifest whose recorded SID is not its profile's, a path that is not
local, an object it cannot find, open or read, and more than 4096 manifests
or paths. A folder grant on a drive root
or the profiles folder has only its own list narrowed. A refusal says
nothing of what a manifest holds. A path that is gone is passed over. The
returned error names each object whose list named the container and could
not be written, or still names it after the write. Each account's AppContainer
profiles stay in that account's own registry and profile folder, and the
records stay for a removal that rolls back. A successful machine removal
deletes the machine sandbox folder at commit. Each account's profiles stay
with that account until its own removal. `SweepManifest` is the same
narrowing for one manifest of the caller's own: `service remove-sandboxes`
falls back to it when a manifest's snapshots cannot be restored; what it
skips, such as a manifest a crash left unreadable, is printed, and only an
access list that still names the container fails the removal. Tests:
`TestSweepTakesBackEveryRecordedSandbox` (a file created inside a folder
grant after the grant is narrowed too, a granted ancestor returns to its
snapshot, and the account's own `Remove` still deletes the profile),
`TestSweepSkipsWhatAnAccountForged`,
`TestAnAccountWhoseNameIsTakenRecordsUnderAnother`,
`TestAMachineFolderAnotherAccountMadeRecordsNothing`,
`TestAForeignAccountFolderIsMovedAsideAtInstall`,
`TestAHeldForeignAccountFolderStaysAndFailsNoInstall`,
`TestNoMachineFolderRecordsNothing`,
`TestRemoveMachineRecordsDeletesTheFolderAndNoLinkTarget`,
`TestRemoveMachineRecordsRefusesAForeignParentAndNamesWhatStays`,
`TestRemoveMachineRecordsDeletesAFolderAnotherAccountOwns` (elevated).

## [KIT-S8] A live grant applies while the container runs

`GrantLive(manifest, grant, expectedID)` adds one grant to a sandbox whose
phase is ready while launches in it may be running. Windows checks access at
each open, so a running process opens the path at once, with no restart
(sandboxing ruling A3). It holds the sandbox's lock shared, as a launch does,
which keeps `Begin` and `Remove` out, and a second lock beside the manifest
(`.live`) alone, which keeps another live grant out (`ErrBusy`). It refuses
an empty `expectedID` and a path whose file identity differs from it, a
sandbox that is not ready or carries an unfinished tree edit (`ErrBusy`),
a missing profile (`ErrNotInstalled`), and a path that already holds an
ancestor's Attributes entry (KIT-S7), which the next `Setup` grants. The
manifest reads `granting` from before the first change until the grant and
the ancestor entries it needs are applied; the entry and its snapshot are
recorded before the access list changes, exactly as `Setup.Grant` records
them (KIT-S2). A `Prepare` refuses a `granting` sandbox (`ErrBusy`); `Remove`
restores it in full, after a crash too (KIT-S4). A refusal that changed no
access list returns the phase to ready.

Both locks are `LockFileEx` byte-range locks on the lock files, shared for a
launch and a live change and exclusive for `Begin`, `Remove` and the `.live`
lock, so a holder that ends releases them and a waiter can be woken.
`GrantLiveContext(ctx, manifest, grant, expectedID)` and
`RevokeLiveContext(ctx, manifest, path, expectedID)` wait for both locks
with an overlapped request that `CancelIoEx` ends when `ctx` ends, which
reads `ErrBusy` with nothing changed, and their access list edits wait for
their edit locks (KIT-S7) until `ctx`'s deadline at the latest. `GrantLive`
and `RevokeLive` call them with a 10-second context. `Begin`, `Remove` and
`Prepare` take their lock without waiting, as before: a lock another
process holds reads `ErrInUse` for `Begin` and `Remove` and `ErrBusy` for
`Prepare`.

`RevokeLive(manifest, path, expectedID)` takes one recorded grant back from a
ready sandbox the same way: it holds the same two locks, and a running
process's next open of the path fails at once, with no restart. `expectedID`
is the file identity the grant recorded and may not be empty; a path no
grant records is `ErrNotGranted`. It refuses with no change a revoke that
cannot be exact: an ancestor's Attributes entry (KIT-S7), a grant that holds
another recorded grant or an Attributes entry, and a grant that lies in
another recorded folder grant, whose entries it inherits. The manifest reads
`revoking` before the first access list changes, and the revoke is captured
as `Remove` captures it, so `Prepare` refuses a `revoking` sandbox
(`ErrBusy`) and `Remove` restores it in full, after a crash too (KIT-S4).
The path and everything below it lose the container's entries and keep every
other entry; the path's list is compared with its snapshot
(`Removal.Changed` names one someone else changed since), no path below may
still name the container, and the entry leaves the manifest. The
Attributes entries above the path stay until the sandbox is removed; they
let the container read a folder's attributes and nothing more.

Tests: `TestGrantLiveWhileLaunched`, `TestAStoppedLiveGrantIsRestored`,
`TestRevokeLiveWhileLaunched`, `TestAStoppedLiveRevokeIsRestored`,
`TestConcurrentLiveGrantsKeepEachOthersAncestorEntries`,
`TestBoxRuntime`, `TestRemoveFolderWhileRunning`.

## The application box

`box` runs an application inside its box: one AppContainer per app and
workspace (sandboxing rulings A1, A2, A3), started on request by
`openabstractions run`. It uses `sandbox` for every effect on the machine and
the facade's supervision for the process (FAC-P3). Boxes run on Windows; on
every other platform each call returns `sandbox.ErrUnsupported`.

## [KIT-B1] One box per app and workspace

`Locate(root, app, workspace)` names a box with no effect. `app` is 1 to 40
lower-case ASCII letters, digits and hyphens, not starting with a hyphen
(`identity.ValidBoxApp`). The workspace is an existing local folder that is no
link; its id is the first 16 lower-case hex digits of SHA-256 over
`oa.box.workspace`, a NUL and the folder's file identity (`identity.FileKey`),
so a renamed folder is the same box. The profile is
`oa.app.<app>.<workspace id>` and the rights subject `box:<app>/<workspace id>`
(identity ID-O1). The box's record (`box.json`), kit manifest and locks live
in `root\<app>\<workspace id>`; the box is never given that folder. `Open`
takes the box's session lock alone: a second session of a running box is
refused with `ErrRunning`. `root` is created private to the account when it is
absent and is never judged afterwards, since a running box's ancestor entry
(KIT-S7) stands on it.

## [KIT-B2] What a box is never given

A workspace, a folder the program runs from and every granted folder is
refused (`ErrWorkspace`) when it is a drive root, the person's home folder,
or a folder that holds, is or lies in a protected path. The protected paths
are the box root, each path the caller adds (`openabstractions run` adds the
runtime's state, OA's whole data folder and its own program's folder), and
the person's key, credential and browser folders: `.ssh`, `.gnupg`, `.aws`,
`.azure`, `.kube`, `.docker`, `.config`, `.git-credentials`, `.netrc`,
`.npmrc`, `.pypirc`, `.claude`, `.claude.json`, `.codex`, `.cargo`,
`.huggingface` and `.cache` in the home folder, the Windows credential,
protect, crypto, certificate and token broker folders, the per-app
`Packages` folder, the gcloud, GitHub CLI, 1Password, Bitwarden and KeePass
folders, and the Chrome, Edge, Brave, Chromium, Vivaldi, Firefox and Opera
profile roots. A grant that changes files (the workspace, a modify grant) is
also refused in the Windows folder, Program Files, ProgramData and the
account's `Programs` and `WindowsApps` folders, and when it is or holds a
folder on the program search path (`PATH`), existing or not: programs there
run outside the box. It is also refused when it is, holds or lies in the
account's Start menu (`Microsoft\Windows\Start Menu` under each roaming data
folder): Windows runs its `Startup` folder's programs at sign-in, and its
shortcuts start what the person opens there. It is also refused when it is,
holds or lies in a PowerShell profile folder, `WindowsPowerShell` or
`PowerShell` in the account's Documents folder (under the recorded profile and
where the known folder puts it): PowerShell runs its profile scripts as the
person at every start (box files ruling of 2026-11-23). A read-execute grant
may read them. The folders given to a box are the box's to change, with the
files the person later runs from them, such as a project's git hooks and
build scripts; 0.9.0 states this as a known limit. A
protected path that does not exist yet is compared by its spelling, ignoring
case. Every folder above comes from what the operating system records,
never from the starter's environment: the home folder is the profile list's
(`layout.AccountHome`), the data folders are `AppData\Roaming` and
`AppData\Local` under it and the account's RoamingAppData and LocalAppData
known folders, the Windows folder is the one the kernel reports, Program
Files, Program Files (x86) and ProgramData are the machine's registry
records, and the program search path is the environment's `PATH` together
with the machine's and the account's recorded `Path` (`layout.AccountSearchPath`).
A recorded folder that cannot be read refuses the grant. A forged
`USERPROFILE`, `HOME`, `LOCALAPPDATA`, `APPDATA`, `ProgramFiles` or `PATH`
moves no boundary. An elevated account starts no box and grants nothing to one: its
grants could reach programs that run with administrator rights. A box given
one of those folders could reach every project, the person's keys, the
records that bound it, or programs that run outside it.

A folder an app asked for and the person allowed (`Session.Grant`,
`Session.CheckGrant`, and a kept folder recorded that way) is also refused
when it is or lies in the profile's application data: an AppData folder
(Roaming, Local, LocalLow, or a data folder the person moved) or a folder of
the home whose name starts with a dot. The home's own `AppData` folder counts
whatever folders the person moved. A folder below the Temp folder of each
recorded local data folder stays admitted; Temp itself does not. Apps keep their settings, keys and caches there,
and a box receives such a folder only when the person picks it
(`GrantFolder`, the person's own command) or it is the app's own run-from
folder (ruling 49 item 1). The secret folders above are the second check.
Test: `TestARequestedFolderInTheProfileDataIsRefused`.

## [KIT-B3] A session's grants

`Open` restores what a stopped session left (KIT-B5), then in one `Setup`
grants: the program's folder and each `ReadExecute` folder read-execute,
unless the container already reaches it through ALL APPLICATION PACKAGES as
the Windows and Program Files folders do (`sandbox.Reaches`); the workspace
modify; and each folder kept in the box's record whose file identity is the
one the person gave. A kept folder that moved or is gone is skipped with one
diagnostic line, and the person gives it again. Every grant goes through
`GrantBound` with the identity read at that moment. Ancestor attributes
follow (KIT-S7); unreached ancestors are reported in one line. `Prepare` then
checks every grant the session needs and holds the sandbox for the session's
life (KIT-S3).

**Widenings (ruling 49 item 1).** `Options.Widenings` is the app's declared
widenings, each a kind and the upstream issue that needs it. Only an
adopter's signed declaration carries any; an app the person boxes gets none
(box state ruling of 2026-11-23). `ancestor-attributes` adds the app's
capability (KIT-S7) to every process the session starts. `write-attributes`
admits `Options.ReadExecuteAttributes`, run-from folders granted read-execute
plus `FILE_WRITE_ATTRIBUTES` (`sandbox.ReadExecuteAttributes`); without it,
`Open` refuses such a folder before anything changes. Every other box keeps
the narrow grant. Tests: `TestWideningsAreDeclaredWithAReason`,
`TestWideningsReachOnlyTheDeclaringBox` (an access list dump shows
write-attributes on the declared folder alone, and the boxed child's token
carries the app's capability only when declared).

## [KIT-B4] The box's home and environment

The box's home is the folder Windows keeps for its profile
(`sandbox.ProfileFolder`), which the container reaches with no grant and which
outlives the session. `Environment(base, home, extra...)` keeps from `base`
only the system's folder and machine variables (`SystemRoot`, `windir`,
`SystemDrive`, `ComSpec`, `PATH`, `PATHEXT`, the Program Files and
ProgramData variables, `ALLUSERSPROFILE`, `PUBLIC`, `OS`, the processor
variables), the terminal and locale variables (`TERM`, `COLORTERM`,
`WT_SESSION`, `WT_PROFILE_ID`, `LANG`, `LANGUAGE`, `LC_*`, `TZ`) and the
names `extra` lists, which carry no credential. Every other variable stays
outside the box. It then names `home`, `roaming`, `local` and `temp` under the
box's home as `HOME`, `USERPROFILE`, `APPDATA`, `LOCALAPPDATA`, `TEMP` and
`TMP`. `Start` runs the program in the container with
no capability, or with its app's capability alone when its declaration
carries the `ancestor-attributes` widening (KIT-B3), and no network
capability; every
process it starts stays in the box and the session's job.

## [KIT-B5] The end of a session and recovery

`Close` lets go of the launch hold and removes the session's grants from the
manifest (`Remove` keeping the profile, KIT-S4), after the caller has seen the
program's whole job end. A boxed program that shares this process's console
cannot write keystrokes into its input: Windows refuses `WriteConsoleInput`
from an AppContainer. It can change the console's input and output modes,
and it can write terminal queries whose replies the console queues as input
for the next reader. `GuardConsole` records the console's state before the
program starts (on Windows, `CONIN$` and `CONOUT$` whatever the standard
handles are, with their modes); nil when the process has no console or the
platform has no guard yet. Its `Release`, called after the boxed program has
exited, discards the input queued meanwhile, restores both modes and closes
the guard's handles; it acts once, and a nil guard does nothing. macOS and
Linux will implement it with `tcgetattr`, `tcflush(TCIFLUSH)` and
`tcsetattr`. A `Session` guards the console its program shares; a caller
that starts a boxed program on this process's console without a `Session`
uses `GuardConsole` itself (ruling 2026-11-23 KIT-B5 ConsoleGuard). A caller
that cannot `Close` calls `ReleaseConsole` on every way out once the job is
stopped. A removal a
live grant holds back, or another sandbox's edit of a shared access list
(`ErrBusy`, KIT-S7), is retried for up to 10 s. A caller that cannot
confirm the job ended leaves the grants in place. The box's next `Open` finds the manifest a stopped or
crashed session left and removes it first, restoring every access list from
its snapshot; it reports how many it restored and each list someone else
changed meanwhile, which keeps that change (sandboxing ruling A3). A failed
restoration refuses the start and names the path. A junction the boxed
program made in its workspace is restored as itself (KIT-S2) and never stops
the restoration, whatever it names. Windows lets a boxed program point a
junction only at a folder it may change, and refuses it any change to an
access list (measured).

## [KIT-B6] The person gives a box one more folder

`Session.Grant` and `GrantFolder(root, app, workspace, folder, access,
protected)` give a box one folder, modify or read-execute, after KIT-B2's
checks. The folder and its file identity are kept in the box's record first
(ruling O4), widening an access kept before. A box whose session lock another
process holds is running: the folder is applied with `GrantLive` (KIT-S8),
which waits on the sandbox's lock for a session between its `Setup` and its
launch; a box not running receives it at its next start (KIT-B3).
Each start records its run-from folders in the box's record: the program's
folder, `ReadExecute` and `ReadExecuteAttributes`. A folder the app asked for
(`Session.Grant`, `CheckRequestedFolder`, `GrantRequestedFolder`) is refused
modify when it is, holds or lies in one of them, and a record that cannot
be read refuses it. A kept requested folder that overlaps a start's run-from
folders is skipped at that start with one diagnostic line. A folder the
person picked keeps the rules above (step 10b ruling S1). Test:
`TestARequestedFolderMayNotChangeWhatTheBoxRunsFrom`.
`CheckLaunchFile(root, app, workspace, file, secrets)` refuses a file a
launcher reads to start the box when it lies in the box root, the
AppContainer homes, or the workspace or a kept folder of any box under the
root; with `secrets` it also refuses one that overlaps the person's key
folders (KIT-B2). This box's record that cannot be read refuses the file
(step 10b ruling S2). Test: serve
`TestBoxOpenRefusesLaunchFilesTheBoxCouldWrite`.
`RemoveFolder(ctx, root, app, workspace, folder)` ends one such folder
(ruling O4): it leaves the box's record first, so the box's later sessions
no longer receive it, and a running box loses it at once through
`RevokeLiveContext` (KIT-S8), which waits on the sandbox's lock until `ctx`
ends. When `ctx` ends first, and for a folder the running box cannot lose
exactly, `RemoveFolder` stops the box's session: it marks the session's job
record stopped, terminates every job the record names through a handle
duplicated from the launching process, and waits for their processes to
end. The stopped session admits no member and starts nothing more, and the
box's next start runs without the folder. The error names the folder and
says the box was stopped. No path leaves a removed folder reachable after
`RemoveFolder` returns, unless its error says the box could not be stopped.
A folder the running session never received is no error. The workspace
itself is refused: removing it is removing the box (KIT-B7). A
folder that is gone is matched by its spelling. Only the person's own
command calls these; a process in a box reaches neither its record nor its
manifest.

Tests: `TestBoxRuntime` (a real box starts; identity reports its SID and box;
a folder granted while the program runs opens without a restart; every
access list is restored), `TestBoxRecoversStoppedSession`,
`TestBoxRefusesFolders`, `TestBoxBoundariesIgnoreForgedEnvironment` (a
child process with a forged profile environment still refuses the real
home, key, browser and program folders), `TestRemoveFolderWhileRunning` (a
folder removed while the box runs fails its next open, its access list
equals its snapshot, and the next session does not grant it), `TestBoxEnvironment`, `TestAHardLinkedFileIsGivenReadOnly`, `TestBoxPythonActsAsApp`,
`TestABoxMadeJunctionDoesNotPinItsGrants` (a real box makes junctions in its
workspace; its end restores every list and its next start succeeds without
granting their target), `TestABoxMadeReparsePointDoesNotPinItsGrants` (a
real box puts a third party's tag on a workspace folder; its end and next
start are clean), `TestAPnpmWorkspaceBoxes` (a pnpm project with
junctions, store hard links and a linked package outside it boxes), serve
`TestBoxedPeerIsNeverThePanel`
(a private copy of Python inside the box reports as the box), serve
`TestRunBoxesAndKeepsGrants` (the `run` and `box grant` commands).

## [KIT-B7] The runtime admits boxes

The runtime admits the AppContainer of every box under its box root to each
of its endpoints, one entry per box SID (identity ID-K1), and never ALL
APPLICATION PACKAGES. `Boxes(root)` lists the boxes by their folders,
`root\<app>\<workspace id>`, deriving each SID from the profile name: a box is
known from the moment its first session makes its folder, and a folder whose
name is no box is skipped. Only the account's own processes write under the
root; a box is never given it (KIT-B1, KIT-B2). The first box's start makes the
root (`Open`); the runtime makes nothing under its state before then and waits
for it (`WaitForRoot`). `HoldAdmission(root)` then takes `admission.lock` alone
for the runtime's life and watches the root for new folders; the runtime admits each
new box, lets its processes check the runtime's own identity
(`AdmitServerQueries`), and records the admitted SIDs in `admission.json`
(`Publish`); a box it cannot admit for another reason it records as failed. A
box's start (`openabstractions run`, `box open`) calls
`WaitForAdmission(ctx, root, sid, runtime)` before it starts the program. It
waits until the record names the box, reading the lock and the record again on
each change the root's folder notification reports and when the runtime stops.
It returns at once when no runtime holds the lock and the `RuntimeWatch` reads
no runtime holding the instance lease of the root's state, since a runtime
admits every box under the root when it starts. While a runtime holds that
lease, a lock it has not taken yet is its start or its first sight of a new
root, and the start waits for it; once that runtime stops, crash included, the
start reads again. A box recorded as failed returns `ErrAdmissionFailed`. The
start waits at most a budget derived from its caller's context, 30 s, and then
starts the program with an advisory line, as for every outcome but the
caller's own cancellation: the endpoints refuse the box's processes until the
runtime admits it. A runtime
that cannot hold the root logs one line and admits no box; every other caller
is unaffected. When a box's folder goes, the runtime drops its SID from every
endpoint at once and from the record. Removing a box deletes its profile and its folder under the root,
and the runtime drops its SID from admission. `Remove(root, app, workspace)`
refuses while a session runs (`ErrRunning`), restores what a stopped session
left from its manifest (KIT-B5), deletes the profile with its home and
deletes the box's folder; a restoration that fails keeps both. A workspace
that is gone is found by the path its record holds. With no state folder
named, `openabstractions run` and `box` keep the root in the runtime state
under the account's recorded local data folder (`layout.AccountLocalAppData`).
The endpoints admit at most 1024 boxes:
a box past that cap is listed under `full` in the record, the runtime writes
one log line naming the cap, and the box's start tells the person that too
many boxes exist (`ErrTooManyBoxes`); its program runs without OA's services.
Every service names a boxed caller by its box subject, and the
caller's own records are its box's (identity ID-O1). Logging takes a box as an
emitter (LOG-B1). The root's files belong to OA: the runtime and
`openabstractions run` read and write them, no third party does, and they may
change in any release. The public box interface is `abstraction.box` (box
admission ruling of 2026-11-23).

Tests: `TestAdmissionHandshake`, `TestASlowRuntimeAdmitsBeforeTheBoxRuns`, `TestAStoppedRuntimeEndsTheWait`, `TestAdmissionRevokesAndHoldsItsCap`,
`TestRemoveBox`, serve `TestRuntimeDropsRemovedBoxesAndReportsTheCap`, serve
`TestBoxRemoveDropsAdmission` (the `box remove` commands end a folder and
remove a real box, and the runtime drops its SID), serve
`TestBoxFoldersIgnoreForgedEnvironment`, serve
`TestBoxedProgramsReachTheRuntimeAsTheirBoxes` (a real runtime admits two
real boxes of one app and image; each reaches the asks and job services as
its box, and neither the other box nor the image outside a box sees its
question or job).

## [KIT-B8] A box peer is a member of its launch's job

A box's AppContainer SID derives from its profile name, and any process of
the account can start a program under it. A peer counts as the box only as a
member of the job object the box's launch created (architect ruling 40,
second addendum; identity ID-O1). `Session.Start` runs the program's first
process suspended in a job that forbids breakaway (supervision `BeforeRun`),
keeps a query handle to that job until `Close`, admits the session's check
to identity (`identity.AdmitBoxMembers`) and writes `job.json` beside the
box's record, naming the launching process by its pid and creation time and
its job handles, before the process runs. Every child of the boxed app stays
in the job. The runtime admits `JobMembers(root, entry)` for every box it
records: it reads `job.json`, opens the launching process, requires its
creation time, this account, no AppContainer and medium integrity or above,
and asks `IsProcessInJob` through a query-only duplicate of each job handle.
A process with the box's SID outside the job gets user-level proof only.
A process that can open a box member, which a low-integrity process of the
account can today, can still start a child in the member's job; the box
processes' own access lists are ticketed (BOX-PROCESS-ACCESS-LISTS).
`Close` removes the record and closes the handles. Linux binds a box peer to
the box's cgroup, and macOS to the spawn audit token's lineage, when those
boxes ship. Test: `TestBoxPeerIsTheBoxOnlyInsideTheLaunchJob`.
## [KIT-R1] The typed refusal

A refusal carries a word the caller reads and a detail the provider's log
keeps. Neither carries engine text.

## [KIT-R2] The words of a refused load

A load the lease refused reads the resource kit's lease word
(`holder.Failure.Word`); a refusal the load made itself reads its own word;
any other failure reads `unavailable`. A GPU fault refusal keeps the Guard's
word (`gpu:resetting`, `gpu:quarantined`). A video or image
whose engine could not load and named no word fails `engine:unavailable`.

## [KIT-M1] Model files proved where they lie

`modelplace.Place` MUST find each pinned file through the provider's
searches, prove it in place by size, SHA-256 and, when pinned, its Git blob
SHA-1, and record where it lies. It copies nothing (VISION 2026-10-01). A
path through a junction or symbolic link is refused. A store search reads
the provider's `StoreFiles`, the stores' names and a whole stored file's
path; the kit imports no provider, and a provider that reads stores adapts
its own source.

## [KIT-M2] The places record

A places record names each pinned file once, with its absolute path and the
owners it may be trusted under: the machine's owners and this account alone.
A record naming another owner, a file of no pin, or missing one is refused;
a refusal names the command that writes the record.

## [KIT-M3] OA's model folders

`modelplace.AdoptModelFolder` makes a folder directly under OA's models root
a model folder of this account (identity ID-D3) and leaves every other folder
as it is.

## [KIT-M4] No copy, no download

The kit downloads no model and copies none; a provider's Setup stages files,
and the kit proves them where they lie.

## [KIT-V1] Admission and the queue

`videoops.Table.Start` admits a video for its caller (inference INF-G5): a
request_id the caller holds names its operation again; one model; a request
the kind refuses is refused before it is queued; a quarantined fingerprint
is refused at once (resource RES-G3). The table runs one video at a time and
refuses `queue:full` and `operations:full` past its bounds.

## [KIT-V2] The model set's bounds

A request is resolved to the set's preset for size auto and rate zero, its
frames aligned to 4n+1; a value outside video@1 is invalid, and one outside
the set's sizes, frames, rate or first-frame use is unsupported_feature.

## [KIT-V3] The first frame

A first frame is read from the provider's own store by digest and becomes the
provider's own PNG of the exact size; a digest the store does not hold is
`content:unknown`, and nothing is generated from the prompt alone.

## [KIT-V4] Cancel

A queued video leaves the queue; a running one is stopped by its kind, which
reads the operation's cancel.

## [KIT-V5] Retention

An ended operation and its request_id stay held for the retention, at least
24 hours; its result is removed from the store with it unless another held
operation delivers the same digest. The rule covers every output a kit
provider generates, an image as well as a video. A provider that publishes
through `providerhost` `OutputWriter` turns it on with `RetainOutputs`: each
publication is recorded, and `SweepOutputs` removes a copy 24 hours after its
last publication unless a content call named it within a reader's idle
lifetime. PyTorch's image path uses it. Other `OutputWriter` providers keep
their outputs until they turn it on.

## [KIT-V6] The GPU around a video

A video waits while the machine is in Modern Standby or the driver is coming
back from a reset, holds the wake lease while it runs (resource RES-G5), and
reads `gpu:reset` and quarantines its fingerprint when its engine is lost in
a recorded reset; any other loss reads `engine:lost`.

## [KIT-Q1] The GPU quarantine commands

A provider's `gpu list` prints each request its GPU fault handling paused
after a driver reset, with its key, strikes, until when and what it
dispatches, and names a damaged quarantine file with where it was moved;
`gpu clear KEY` (or `--all`) lets a paused request run again (resource
RES-G3). Only a person runs them.

## [KIT-E1] The runtime programs a provider admits

A provider's endpoint admits the runtime programs its installation names: the
installed runtime beside the provider (both forms on Windows), or the clean
absolute paths `--runtime-program` names. The connecting process never
names them.

## Engine packages

An engine package is one engine's files with one manifest, `oa-engine.json`
([engine.thrift](engine.thrift), architect rulings 2026-11-24 item 46, point
3, as item 47 amends it). The manifest is the same for every modality: it
names the capability contracts the engine serves, the binding it is reached
through, its builds, and the parts of the model set it takes.

## [KIT-PK1] The manifest

`oa-engine.json` holds one `EngineManifest`, read with its generated reader.
A reader refuses a file above `max_manifest_bytes`, an unknown field, an
unknown binding kind, kit, implementation, loan kind or processor, and a value
outside its declared bound. `binding.kind` is `oa-ipc`, `http-inherited`,
`http-path` or `loopback`, and `binding.kit` names the reviewed kit binding
whose launch and request checks apply. `http-path`: the engine binds an
AF_UNIX path in INF-EL2's launch folder and serves HTTP there; the launcher
binds each connection to the engine's tree with `BindUnixServer`. It is
interim, for a reviewed `llamacpp` build alone. `binding.reason` says why the
engine is reached on an interim or deprecated binding, as one sentence a person
reads in the engine's Technical details. It is required for
`http-inherited`, `http-path` and `loopback`, and refused for `oa-ipc`; the
reader refuses a mismatch with `bad_value`. Each build pins its program, every file of the engine
folder by size and SHA-256, its app-local runtime, the archives it installs
from, the publisher entries its review excludes, and that review. Each part
names its role, the formats it reads, whether a launch needs it, and its loan
kinds in order of preference; `path` is a read-only grant on the verified
files.

## [KIT-PK2] Modelhost's engine pins are package data

Modelhost carries its engine packages inside its signed program:
`llama.cpp-vulkan` (llama.cpp b10825, `chat@1`, `embed@1`, `preload@1`) and
`stable-diffusion.cpp-vulkan` (master-843-462d675, `video@1`). It reads each
engine pin from the package's build for the running platform, and holds no
compiled pin. A package it launches serves the contract it is launched for;
any other package is refused before a start. A package it launches names the
kit binding it implements: `llamacpp` with `http-path` (the publisher's
llama-server on INF-EL2's socket path), or `sdcpp` with `http-inherited`
(OA's sd-server on KIT-PK4's endpoint) or `loopback` (the publisher's
sd-server until OA's build is published). Each declares its reason in
`binding.reason`.

## [KIT-PK3] Loans from the manifest

A pin takes model loans (KIT-MB7) when the package's `weights` part lists a
loan kind ahead of `path`. The bundled publisher build lists `path`. The
package `TestLiveLoanChat` reads for OA's build (adopters/llamacpp) lists
`device:vk_nt` and then `mapping`.

## [KIT-PK4] The inherited endpoint

An `oa-ipc` package's engine serves its contracts on an endpoint it inherits
(architect ruling 47, choices 14 and 16, and its addendum). The launcher
creates the AF_UNIX listener at its launch directory's socket path (INF-EL2)
with `enginelaunch.NewInheritedEndpoint`: not inheritable when created, then marked
inheritable only for the start's explicit handle list (FAC-P1), the endpoint
and the launcher handle (`oa-launcher:<H>` in `ABSTRACTION_LAUNCHER`) beside
the standard ones. `{endpoint}` in the manifest's arguments
expands to `oa-endpoint:<N>`. The launcher closes its copy with `Handed` as
soon as the start returns. It reaches the engine through
`enginelaunch.EndpointClient`, whose every call dials and binds the server
with identity `BindInheritedUnixServer` against the engine's job before a
byte is sent, and rechecks the binding before every read and write; any
other server is refused with `ErrEndpoint`. The engine is ready when
endpoint@1 `Describe` states every contract in `serves` ready, and its tree
holds no TCP or bound UDP socket at readiness and at each watch
(`CheckSocketOnly`). On Windows the engine names its launcher by the handle
it inherits, which it holds for its lifetime; it reads no other process by id. The engine
admits only its launcher by the kernel's peer id: the C++ receiver `abstraction/ipc/receiver.hpp` and the Python
receiver `abstraction.ipc.receiver` (ruling 47, choice 15; abstraction-ipc
IPC-L4); a package's program is therefore the process the launcher starts,
and a Python engine names the real interpreter, since a venv `python.exe`
redirector or `py.exe` would be the engine's parent and every call would be
refused. The launcher holds the socket file open without delete sharing
until the launch ends, so no other listener's file can be moved onto the
path. An `http-inherited` engine takes the same endpoint and admission and
serves HTTP on it; the launcher's HTTP client, `enginehttp.NewInheritedClient`,
binds each connection as `EndpointClient` does. OA's sd-server
(adopters/sdcpp) is one: `--listen-ip oa-endpoint:<N>`, its admission
`receiver.hpp`'s. Held by: `go/engineproc/endpoint_windows_test.go`
(`TestAnEngineServesItsInheritedEndpointAndAStrangerIsRefused`),
`go/engineproc/launcher_windows_test.go`
(`TestLauncherHandleIsTheOnlyProcessHandleHanded`), the receiver examples'
`TestReceiverNamesItsLauncherByTheInheritedHandle` and
abstraction-provider-modelhost `TestModelhostRelaysAnOAIPCEnginePackage` and
`TestVideoServesOnTheInheritedEndpoint`.

## The engine interface

One interface reaches every engine (architect ruling 2026-12-12, engine
interface): the shared base `abstraction.provider/engine@1`
([engine_base.thrift](engine_base.thrift)) and one typed interface per engine
type (inference CONTRACT.md "Engine types"). An engine author implements the
handlers with OA's engine SDK and calls its `serve` (KIT-EI5).

## [KIT-EI1] Handlers

`Base` is the handler set every engine serves beside its type's: `load` and
`unload` at runtime with the process warm, `load_adapter` and
`unload_adapter`, and `memory`, which the resource ledger reads (KIT-P5). A
handler takes typed records, the language's streams and views of mapped
memory (idl/LANGUAGE.md DEF-E11), and returns its record. Cancellation
reaches a running handler as the language's own (a Go `context.Context`, a
C++ `abstraction::engine::Cancellation`); the SDK then ends the call with
`Done` `cancelled`. A refused, failed or unserved call ends with `Done` and
its reason. `Done` is the one end record; a type's reply record says how a
call that ran to its end finished. `Fault` reports a failure beneath every
request. Logs stay on stderr (KIT-P2).

## [KIT-EI2] One definition of a loan

A lent model stays storage's `Loan` (loan.thrift, STO-N4). `load` and
`load_adapter` take it as `view = "loan"`: the channel carries a reference to
the lent document, the SDK reads it with loan.thrift's receivers, and the
handler gets a `Model` whose parts, by role and in the order the engine loads
them (KIT-MB4), are read-only views of the regions OA holds. The engine maps
or imports each part in place (KIT-MB7, KIT-MB8). Every lent region is
aligned to `region_alignment`. The SDK maps every view read-only, and a write
through one faults. A view stays valid until `unload` or `unload_adapter`
returns. A `load` or `load_adapter` that ends without its reply, cancelled,
refused or failed, releases its views before the SDK sends `Done`, and OA
ends that loan's lease.

## [KIT-EI3] Bytes in mapped memory and streams

No value over `inline_limit` rides a frame. The channel follows IPC-F1, its
frame body limit identity's `ipc_default_max_frame`, and its records are in
Apache Thrift's compact protocol (idl/LANGUAGE.md DEF-E10). The generator
refuses a handler whose record parameters together, reply record, events record or
record-stream record may encode past one frame less `frame_reserve`. A
conversation, a long prompt and any other input that may outgrow a frame
travel on a stream: a byte stream, or a record stream that carries one record
per chunk. Until engine-media@1 lends sections, a mapped view's bytes ride
the call frame, and the launcher refuses a call frame past the limit. Engine
code depends on none of this.

## [KIT-EI4] Records

The generated readers refuse a malformed varint, a length past the frame, a
known field of the wrong type, a repeated field, a missing required field, a
value outside its declared bound, an unknown member of an enum declared
`unknown = "refuse"`, nesting deeper than 64 and trailing bytes. They skip an
unknown field of any type, so a newer peer's additions reach an earlier one
unread. The Go reader's binary fields alias the frame. Held by
`idl/gen/compact_test.go`: `TestCompactKnownAnswer` (bytes worked from the
compact protocol specification, in Go and C++), `TestCompactHandlerShapes`
and `TestCompactRefusesOutsideTheProfile`.

## [KIT-EI5] The channel and serve

A package whose binding is `oa-engine` serves its handlers through the
engine SDK. Its launcher makes the channel with `enginechannel.NewHandoff`
before the start (ruling 8). On Windows that is one instance of OA IPC's
named-pipe transport under a random name, with this account's door and an
instance limit of one; the launcher opens the client end itself at
identification-only impersonation level (identity `listen.HandedPipe`) and
the engine inherits it through the start's handle list. Elsewhere it is two
pipes, which the engine inherits through `Spec.Inherit` at the numbers the
launcher holds them by. `ABSTRACTION_ENGINE` names the engine's end:
`oa-engine:<H>`, or `oa-engine:<read>,<write>` with those numbers. The engine's end
has one other end, the launcher's, so no peer check applies.

Each frame body is one `Frame`, at most identity's `ipc_default_max_frame`
bytes. The SDK's `serve` describes the handler sets the engine constructed
in a `ready` frame, one `ServiceState` in facade endpoint@1's words for
each (FAC-B1). It runs each `call`
on its own thread through the service's generated dispatch, and turns
streams, events and cancellation into `chunk`, `end`, `event` and `cancel`
frames. A `reply` carries the reply record, and `Done` says how a call
without a reply of its own ended or why any call did not finish. `report`
sends a `Fault` beneath every request. A lent model's views stay mapped from
its `load` until its `unload` returns (KIT-EI2). The launcher's
`enginechannel.Channel` runs calls concurrently, cancels a call when its
context ends, and shows an engine's `Done.detail` with its control
characters removed. The generated `<Service>Client` calls a running engine's
handlers over it. When the launcher closes its end, `serve` cancels every
running call, waits for its handler and returns. Held by `enginechannel`'s
`TestLaunchServesBase`, on the platform the test runs on.


## [KIT-EI6] Input pacing

An engine whose SDK paces its input lists `abstraction.provider/engine-flow@1` in its
`ready` frame. A launcher that reads it sends one `credit` frame with request 0 before any
call. From then on the engine sends a `credit` frame, with the call's request and the
stream's param, each time a handler takes one chunk of an input stream. The launcher keeps
at most identity's `ipc_default_max_frame` bytes of each input stream's chunks
unacknowledged, and may always send one chunk when none is unacknowledged. A credit with no
unacknowledged chunk, or for a call that has ended, is dropped. In its own memory a launcher keeps
only the chunk of each input stream it is reading and sending, and no copy of a sent chunk. An engine that does not list the service receives no
`credit` frame and is not paced. A stream waiting for credit ends with its call's
deadline, cancel or reply.

## [KIT-EI7] An engine that stops reading

A launcher MUST treat an engine of binding `oa-engine` or `oa-ipc` as stuck when a frame
or request it is writing to the engine moves no byte for identity's `ipc_io_idle_ms`. It
then logs the package, model, PID and the write that stalled, closes the channel, stops
the process by its PID, and answers every open call on that engine `unavailable` with
detail `engine:not_reading`. The model counts as unloaded and loads again at its next call.
No call is repeated. Output silence is never a sign of a stuck engine. A call that runs
past its cancel by more than `ipc_io_idle_ms` is logged and keeps running. An engine keeps reading its
channel while it computes: a call's handler never blocks the engine's reader.

## Reviewed engine bindings

The clauses below are provider-binding requirements. Their historical `INF-`
rule IDs remain unchanged; the corresponding inference sections forward here.
The current shared implementation is in this module's Go packages. Generic
authenticated-file checks belong to facade `programfiles`; generic child
environments belong to facade `supervision`. The mandatory pure image request
safety is shared from inference `mediationcontent`, with the same typed reasons.
[The 0.8 migration guide](MIGRATING-0.8.md) maps the changed Go import paths.

The inference-owned prerequisites remain there: [INF-A2 and INF-A4 admission](https://github.com/openabstractions/abstraction-inference/blob/main/CONTRACT.md#admission),
[INF-I1 image edits](https://github.com/openabstractions/abstraction-inference/blob/main/CONTRACT.md#image-edits)
and [INF-EL1 child environment](https://github.com/openabstractions/abstraction-facade/blob/main/CONTRACT.md#generic-child-environment).
References to these rules below compose those requirements with the binding;
their ownership does not move with these engine clauses.

## llama.cpp

A provider that starts llama-server enforces the conditions of the llama.cpp
b10825 security review
(`research/security-reviews/llama.cpp-b10825-win-vulkan-x64.md`) that concern
its options, its environment and the media it is sent. The shared provider
kit `go/llamacpp` holds them once; the Lemonade and modelhost
providers use it, and each may refuse more on top.

**[INF-LC1] Forbidden options.** The provider never passes, and refuses in
any configured or requested argument, the options of review condition 2 in
every spelling b10825 accepts, alone or as `--option=value`:
`--sleep-idle-seconds`, `--host`, `--rpc`, `--tools`, `--tools-runtime`,
`--agent`, the MCP options, `-hf` and its `--hf-*` forms, `--model-url`,
`--mmproj-url`, `--docker-repo`, `--spec-draft-hf`, `--models-dir`,
`--models-preset`, `--media-path`, `--path`, `--ui-config-file`,
`--slot-save-path`, `--log-file`, `--log-prompts-dir`, `--video-ffmpeg-dir`
and `--cors-origins`. A provider's own allowlist of options a person may add
admits none of these spellings.

**[INF-LC2] Forbidden environment names.** llama-server never receives a
variable named `GGML_*`, `MTMD_*`, `LLAMA_*`, `HF_*`, `HTTP_PROXY`,
`HTTPS_PROXY`, `ALL_PROXY` or `NO_PROXY`, in any letter case, whatever the
provider's allowlist says. `LLAMA_API_KEY` is the one exception: a provider
that makes a per-launch key passes it under that name, and a provider that
makes none refuses it.

**[INF-LC3] Chat media.** A chat content part reaches llama-server only as
text, as an image the provider decoded and encoded itself, or, where the
provider admits audio, as audio it recognised. An image URL must be a
base64 data URL declaring `image/png` or `image/jpeg` whose bytes are that
format, at most 16 MP by its header before any pixel is decoded; it is
replaced by the provider's own 8-bit NRGBA PNG data URL. Audio data must be
WAV, MP3 or FLAC by its leading bytes, given as OpenAI's raw base64 in
`input_audio.data` or as a base64 data URL declaring `audio/*`; it is
replaced by the provider's own standard base64 of the same bytes, raw in
`data` and as a data URL naming the detected type in `url`. An http(s) URL,
a `file:` URL, video, WebP, GIF, BMP, any other image or part type, and data
that does not decode are refused before the request leaves the provider.

## stable-diffusion.cpp

Image work may reach stable-diffusion.cpp's `sd-server` through any
OpenAI-compatible model server: Lemonade runs it for its image routes, and
`sd-server` serves the OpenAI routes itself. The conditions of the
stable-diffusion.cpp master-843-462d675 review (`../../research/security-reviews/stable-diffusion.cpp-master-843-462d675.md`)
and its video addendum (`../../research/security-reviews/stable-diffusion.cpp-master-843-462d675-video-addendum.md`)
that concern request text and size are held once in the provider kit
`go/sdcpp`. Inference applies them to every image request, and
the Lemonade provider applies them again to each body it forwards.

**[INF-SD1] Engine directive.** `sd-server`'s `/v1/images/*` and
`/sdapi/v1/*` routes read request parameters, LoRA file paths included,
from a JSON block between `<sd_cpp_extra_args>` and its closing tag in the
prompt. An image request whose prompt or any extension value carries the
opening tag `<sd_cpp_extra_args` is `invalid` with reason
`prompt:engine-directive` at step 1 of INF-A2, whichever model server would
serve it. The match ignores letter case and folds full-width forms
(U+FF01..U+FF5E), the small less-than sign and low lines (U+FE64,
U+FE4D..U+FE4F), the long s, dotless i and Kelvin sign, and drops format
characters (category Cf) and non-spacing marks (Mn) before comparing. A
provider forwarding image work toward `sd-server` refuses the same tag in
every text value of the body; that refusal ends the request `invalid` with
the same reason.

**[INF-SD2] Image size.** `sd-server` decodes request images against the
request's width and height and allocates their product in C `int`
arithmetic; with size `auto` it takes the size from the input image. An
OpenAI-compatible model server receives a size of 64..4096 on each side and
at most 4,194,304 pixels (2048 × 2048); a larger size is
`unsupported_feature` with reason `size:<width>x<height>` at step 3. Each
edit input sent to such a server is a PNG, JPEG or WebP whose header, read
before any pixel is decoded, names at most 4096 on each side and 4,194,304
pixels. A larger input is `unsupported_feature` with reason
`size:engine-bound` at step 5, and a header that does not parse as the
declared type is `invalid` with `content:media-type`. A provider's
forwarding refusal of a size or input beyond that bound ends the request
`unsupported_feature` with reason `size:engine-bound`.

**[INF-SD3] Request form.** A provider forwarding image work toward
`sd-server` forwards only the fields inference's OpenAI-compatible adapter
sends (`model`, `prompt`, `n`, `size`, `response_format`, the `seed` its
`Config.ImageFields` writes as an integer 0..2147483647 (INF-A4), and the
edit files `image` and `mask`), each once, as its own encoding of the checked
values. `sd-server` reads a mask's luminance, white marking the area to
change, and ignores alpha; the Lemonade provider converts an INF-I1 mask to
that form.
Any other field or part, a repeated or transfer-encoded part, and a body
that does not parse end the request `invalid` with reason
`request:engine-form`. It reads a body only while it holds its request slot,
bounded by the caller's share of the request table, which its input images
fit together, and the text fields.
It serves no model that resolves to a Lemonade collection: an Omni
collection's tool calls send `generate_image` and `edit_image` to
`sd-server` past these checks.

A provider that launches `sd-server` itself with a video model applies the
video addendum's launch and request conditions, also held in
`go/sdcpp`:

**[INF-SD4] Command line.** The provider builds `sd-server`'s arguments from
typed fields (`sdcpp.Args`): `--listen-ip 127.0.0.1` and the port it
chose for the publisher's build, or `--listen-ip oa-endpoint:<N>` and no
port for OA's build (KIT-PK4), `--diffusion-model`, `--t5xxl` and `--tae` naming a Wan set's pinned
files or `--diffusion-model`, `--llm`, `--vae`, `--audio-vae` and
`--hires-upscalers-dir` naming an LTX set's pinned files and its upscaler's
folder (LTX addendum, amendment 1), or for OA's build
`--hires-upscaler-file <name>=<path>` naming the upscaler file itself and no
folder (ruling 2026-11-28, amendment "the upscaler folder"), and only the reviewed device, memory and logging options (`--fa`,
`--diffusion-fa`, `--diffusion-conv-direct`, `--vae-conv-direct`,
`--offload-to-cpu`, `--auto-fit`, `--max-vram` with one number,
`--backend` with `cpu`, `vulkan0`..`vulkan7` or module assignments of them,
`-t`, `--vae-tiling`, `--temporal-tiling`, `--vae-tile-size`, `-v`,
`--color`). `sdcpp.CheckFlag` refuses the addendum's condition 4 options by
name in every spelling, `-M`/`--mode`, `--rpc-servers`, `--serve-html-path`,
the other directory options, every other model path, `--mmap`, every
default-image and prompt-file option, `--hires*`, `--sigmas`, the cache
options and `-l`/`--listen-ip` other than `127.0.0.1` among them, before any
reviewed option is read.

**[INF-SD5] Environment.** The engine starts from the provider kit's clean
environment (INF-EL1), and `sdcpp.ForbiddenEnvironment` refuses names
starting `GGML_`, `SD_`, `VK_` or `HF_` and the proxy variables in any letter
case even if one were added to the provider's allowlist.

**[INF-SD6] Video request.** Every body sent to `/sdcpp/v1/vid_gen` is built
by `sdcpp.BuildVideoRequest` from the provider's preset and checked by
`sdcpp.CheckVideoRequest` before it leaves: one JSON object with only
`prompt`, `negative_prompt`, `width`, `height`, `video_frames`, `fps`,
`seed`, `sample_params` (`sample_steps`, `sample_method`, `scheduler`,
`flow_shift`, `guidance.txt_cfg`, and `custom_sigmas` when the preset sets
its own table), `init_image`, `output_format` and `output_compression`,
each once, and `hires` for a preset's two-stage size. A two-stage size is
sent at half its width and height, a multiple of 32, with `hires` holding
exactly `enabled` true, `upscaler` (a name with no separator or model-file
extension), `steps` 1..8 and `custom_sigmas` (`steps`+1 values in 0..1,
strictly decreasing, ending at 0), and no `init_image`. An LTX set's frames
align to 8n+1. The size is one of 832×480, 480×832, 1280×704, 704×1280 and
512×512, and a provider's model set may narrow it; `video_frames` is 4n+1
in 5..121; `fps` 1..30; `sample_steps` 1..8; `txt_cfg` 0..10;
`flow_shift` 0..20; `custom_sigmas` is `sample_steps`+1 values in 0..1,
strictly decreasing and ending at 0, set by the preset alone; each prompt at
most 2,048 bytes of UTF-8 with no control character or line break (the
engine echoes it into its log); `output_format` `webm` or `avi`. Any other key is
refused by name. A refusal ends the request with reason
`video:engine-bound`, or `size:engine-bound` for a size.

**[INF-SD7] Video answer.** A job answer is read with a cap of 100 MiB. A
completed answer whose format or `mime_type` differs from the request's
(`video/webm`, `video/x-msvideo`), whose `frame_count` or `fps` differs from
the values sent, whose decoded container exceeds 64 MiB, or whose leading
bytes are not EBML `1A 45 DF A3` or `RIFF…AVI ` is refused, and the engine's
error text is never read. A WebM whose sound the engine wrote as 16-bit PCM
(`A_PCM/INT/LIT`) is delivered with that sound encoded as Vorbis and the video
frames unchanged (`sdcpp.VorbisSound`); a clip it cannot re-encode is delivered
as the engine wrote it, and the provider's log says why.

**[INF-SD8] First frame.** A caller's first frame reaches `sd-server` only as
the provider's own PNG: `sdcpp.FirstFrame` admits PNG or JPEG whose bytes
are the declared type, at most 16 MiB and 4096 on each side by its header,
crops its centre to the request's aspect, scales it to exactly the request's
width and height, flattens transparency onto black and encodes it again. Any
other frame is refused with reason `frame:engine-bound`.

## Video encoding

**[INF-VE1] Raw frames become H.264 in MP4 with the platform's encoder.** A
provider whose engine returns raw frames encodes them with the kit's
`videoenc`, never with an encoder it bundles. Frames are RGB24
or RGBA rows, top to bottom, of one size with even sides from 32 to 4096,
at 1 to 240 fps; anything else is refused before an encoder starts
(`ErrOptions`). On Windows the kit drives Media Foundation's Sink Writer,
which ships with Windows, through OA's own COM binding: an MP4 container
(`MF_TRANSCODE_CONTAINERTYPE` MPEG-4) holding one H.264 High-profile
progressive video track at the frames' rate and size, at the caller's
average bit rate (at most 2^32 - 1 bit/s, the attribute's width) or 0.4
bits per pixel per frame and at least 1 Mbit/s, each frame lasting exactly
1/fps in 100 ns units. Writes are safe from several goroutines at once;
each frame takes the next index on the encoder's own thread, in arrival
order. The hardware H.264 encoder runs when the machine has one and the
caller did not ask for software; Microsoft's software encoder runs
otherwise, and the answer names which ran (an encoder transform that names
a hardware URL is hardware). The MP4 is fast start: `moov` comes before
`mdat`, moved there by the kit with every chunk offset (`stco`, `co64`)
moved with the data, so a browser plays it while it downloads. When a
32-bit offset would pass 4 GiB once moved, every `stco` becomes a `co64` of
the same offsets; `moov` grows by 4 bytes per chunk, and every offset grows
by that final size. A fast start that fails after the encoder finished
never discards the video: the encoder's own file, `moov` last, is placed,
and the answer reads `FastStart` false. The writer
writes a temporary name in the destination's folder, and Close moves the
finished file to the destination without replacing anything there
(`noreplace`, the rename `modelpack` uses); a destination
that already exists is refused at Create, and one that appears before
Close is refused then and left as it is. A video of no frame, a writer
that cannot finish and an aborted encoder leave no file of theirs. Every
other platform answers `ErrNoSystemEncoder`; no fallback encoder exists.
The delivery's media type is `video/mp4`.

## whisper.cpp

A provider that forwards transcription toward `whisper-server` enforces the
conditions of the whisper.cpp v1.8.4 security review
(`research/security-reviews/whisper.cpp-v1.8.4-win.md`) that concern its
options, its environment, the request and the answer. The shared provider
kit `go/whispercpp` holds them once, with the WAV reader and
writer of inference's `go/wavfile`; the Lemonade provider uses them, and a
provider may refuse more on top.

**[INF-WC1] Options.** `whisper-server`'s command line is exactly
`-m <pinned model> --port <port>`. The provider never passes, and refuses
alone or as `--option=value`, `--host`, `--public`, `--request-path`,
`--inference-path`, `--convert`, `--tmp-dir`, `-vm`, `--vad-model`, `-oved`
and `--ov-e-device` (review condition 3).

**[INF-WC2] Environment.** `whisper-server` never receives a variable named
`WHISPER_*`, `OVERRIDE_VITISAI_*`, `KMP_*`, `GGML_*`, `HF_*`, `HTTP_PROXY`,
`HTTPS_PROXY`, `ALL_PROXY` or `NO_PROXY`, in any letter case (condition 4).

**[INF-WC3] The request.** The provider builds the multipart body itself.
`model` is `Whisper-Large-v3-Turbo`. `file`, named `audio.wav` of type
`audio/wav`, is the provider's own WAV of the caller's samples: the input
must be RIFF/WAVE with format tag 1, 16-bit, one or two channels at
8000..48000 Hz, a RIFF size equal to its length minus 8, one fmt chunk and
one data chunk of whole sample frames; the provider writes its own 44-byte
header and the samples, at most 16 MiB, so the bytes begin `RIFF` and a size
below 2^24. A longer recording ends the request `invalid` with reason
`content:too-large`, and one log line names the engine, the limit and the
minutes of this recording's format that fit. Every other input format is `unsupported_feature` with reason
`format:<media type>`, and malformed WAV ends the request `invalid` with
reason `audio:wav`. `language` is `auto` or
the primary subtag of the request's language in whisper's table, `prompt`
at most 1024 bytes of UTF-8 without NUL, `temperature` a finite number in
0..1, `response_format` one of `json`, `verbose_json`, `text`. No other
field reaches the engine (condition 7).

**[INF-WC4] The answer.** The provider reads at most 4 MiB with status 200,
of type `application/json` for `json` and `verbose_json` and `text/plain`
for `text`, and refuses anything else `unavailable` (condition 8).

## Kokoros

A provider that forwards speech toward Kokoros' `koko` enforces the
conditions of the Kokoros b17 security review
(`research/security-reviews/kokoros-b17-win.md`) that concern its command
line, its environment, the request and the answer. The shared provider kit
`go/kokoro` holds them once; the Lemonade provider uses it.

**[INF-KO1] Command line.** `koko`'s command line is exactly
`-m <pinned model> -d <pinned voices> openai --ip 127.0.0.1 --port <port>`,
optionally with `--instances 1` or `2`; the `text`, `file` and `stream`
modes and any other address are refused (review condition 3).

**[INF-KO2] Environment.** `koko` never receives a variable named
`PIPER_*`, `ESPEAK*`, `ORT_*`, `SSL_CERT_*`, `HTTP_PROXY`, `HTTPS_PROXY`,
`ALL_PROXY` or `NO_PROXY`, in any letter case (condition 4).

**[INF-KO3] The request.** The provider builds the JSON body itself and
sends only `model` `kokoro-v1`, `input`, `voice`, `response_format` `pcm`,
`speed` and `stream` false. `input` holds 1..4096 characters of NFC text:
carriage returns become line feeds, tabs spaces, format characters and
variation selectors are dropped, and NUL, every other control character
except line feed, combining marks and characters NFC would change are
`unsupported_feature` with reason `text`. `voice` is one American or
British voice of the pinned voices file (`af_*`, `am_*`, `bf_*`, `bm_*`),
never a mix; another
voice is `unsupported_feature` with reason `voice:<name>`. `speed` is a
finite number in 0.5..2.0. The provider writes the WAV header of a `wav`
delivery itself; every format but `wav` and `pcm` is `unsupported_feature`
with reason `format:<word>`. It never sends `initial_silence`, `lang_code`,
`stream_format`, normalization, download or volume fields, or load options
(condition 6).

**[INF-KO4] The answer and a crash.** The provider reads at most 64 MiB
less the 44-byte header, with status 200, of type `audio/pcm` or `audio/l16`
at 24000 Hz, little-endian, one channel, and an even, non-zero byte count
(condition 7). A dropped connection or engine exit ends the request
`unavailable` with reason `engine:crashed`; the provider never resubmits
the text, names it in its log by SHA-256 only and admits the next speech
request only after a backoff (condition 8). The backoff refuses speech
alone. A provider whose engine process also serves other profiles stops it
only when no other model has admitted or running work, and its idle stop
(condition 9) likewise waits for work of every profile to end.

## Engine launch

A provider that starts a third-party engine starts it with a clean
environment and confirms where it listens. The shared provider kit
`go/enginelaunch` implements both, and
`go/enginehttp` is the client that reaches the engine; the
Lemonade, TheNoise and modelhost providers use them, each with its own
variable names and values.

**[INF-EL2] No network socket, and the socket's server is the engine.** An
engine that can serve HTTP on an AF_UNIX socket path is given one in a
launch directory the provider creates for that launch alone
(`enginelaunch.NewSocketDir`) under a fixed per-user socket root,
whatever the provider's state folder (`SocketRoot`):
`%LOCALAPPDATA%\oa\s` on Windows, the local application data folder read
from the token's known folder; `$XDG_RUNTIME_DIR/oa` on Linux, or
`/tmp/oa-<uid>` when the runtime directory is unset or is no 0700
directory of this account; `$TMPDIR/oa` on macOS with the same fallback.
On Windows, the kit asks the account profile-view owner whether this
process sees a packaged app's redirected profile. It refuses the default
socket root with `ErrSocketRoot` when the view is virtualized or cannot be
read, before making a launch folder there (VISION 2026-09-17).
For every Windows launch directory, including one under a provider's
explicit root, the kit binds and dials a temporary AF_UNIX socket at the
exact launch path before starting the engine. A connect failure refuses
the launch with `ErrSocketTransport` and removes the directory. This
detects a redirected profile path that accepts a bind but cannot connect.
The kit creates an absent root with the private descriptor below and
refuses a root that is a file or a link, that another principal owns, or
that is open beyond this account and SYSTEM (a DACL that is not protected
or that allows any other principal on Windows; any group or other bit, or
another mode than 0700, elsewhere) (`ErrSocketRoot`, wrapping the helper's
`privatedir.ErrNotPrivate`). The root and each
launch directory are made and checked by OA's one private-folder helper,
abstraction-identity's `go/privatedir` (identity ID-D1), which the span
record folder uses as well (INF-MS7). The launch directory
has a random name, is refused if the path exists, carries a protected
DACL of two entries (this account and SYSTEM) on Windows and mode 0700
elsewhere, and holds the socket `e.sock` and a `held` file its provider
keeps locked (no sharing on Windows, an exclusive `flock` elsewhere) from
creation until the directory is removed. The socket path is printable
ASCII of at most 107 bytes (`MaxSocketPath`); a provider refuses a root
that cannot fit one when it starts (`SocketPathFits`). The engine is given
no port. The provider's client (`enginehttp.NewUnixTransport`) dials the
socket and binds the process the kernel names for its server end
(abstraction-identity ID-T8) before the request's first byte, admits it
only as a member of the engine's contained tree by process id and creation
time, or, without a supervised tree, as the process the provider started,
and rechecks the binding on every read and write; a refused server
receives no byte. A connect error a starting engine gives (the connection
refused, the socket file not made yet, a timeout) is returned as it is;
any other system error, such as the WSAEINVAL a Windows AF_UNIX path in a
packaged app's redirected folder reads, wraps `ErrEngineUnreachable`. Every
engine readiness loop ends once its probe's connects have failed with
`ErrEngineUnreachable` without a break for `UnreachableFor` (3 s), naming the
system error (`UnreachableRun`); the provider kit's `engineproc.Wait`
and the Lemonade and TheNoise providers' own loops keep this rule. Once the engine reports ready over that client, and
again at least every 30 seconds while it runs, the provider reads the
socket owner tables and confirms the engine's contained tree owns no TCP
socket in any state (listening, connecting, established or closing,
outbound connections included) and no bound UDP socket, on any address,
loopback included (`CheckSocketOnly` over identity's `AllSockets`). An
engine that fails is stopped by its own process; a check that fails after
the provider loaded a newer engine for the same model stops only the
engine it checked. The launch directory is removed once the
engine's exit is confirmed, after a stop or a crash. A provider removes
the launch directories under its root that no provider holds and whose
socket answers no dial (`SweepSocketDirs`); a directory whose engine is
still starting is held and stays, so providers can share the root.

An engine that cannot yet serve a socket path keeps the loopback rule: the
provider reads the listener and UDP owner tables once the engine reports
ready, and again while it runs, and confirms the engine's contained tree
holds its TCP listener on 127.0.0.1 at the port the provider chose and no
socket beyond loopback (abstraction-identity ID-T7, `CheckLoopback`), and
every request the provider sends the engine, readiness and work alike,
goes through a client that binds each connection to the engine's tree by
the TCP owner table (`enginehttp.NewClient` or `NewClientWithVerifier`,
ID-T1), so a process that takes the port after the engine exits receives
no byte. These
engines are `sd-server` (stable-diffusion.cpp 462d675, launched by the
Lemonade provider, and by the model host's video kind where OA's build is
not installed), `whisper-server`
(whisper.cpp v1.8.4), Kokoros `koko` (b17) and `lemond` with the engines
it starts (Lemonade 2026.39.1), and TheNoise (0.9.1);
`research/model-bytes/ENGINE-TRANSPORT.md` records what each needs. A
provider applies both rules through one call, `CheckEngineSockets`, which
takes the socket rule for an engine with no port and the loopback rule
for an engine on a port. An engine that fails either rule, or a platform
without owner tables, fails readiness and the provider stops the tree.

After the peer and engine checks, each `enginehttp` connection checks the
original request context immediately before its first write. An ended context
closes the connection before any request byte is written. A caller can use
`enginehttp.WithFirstWriteCheck` to run a check once at that same boundary,
after the context check. The check must return without waiting, doing I/O or
calling into the client. An error closes the connection before the write.
Only `enginehttp` clients use this check. Later writes keep their existing
peer checks.

**[INF-EL3] The GPU library path gate.** Before every launch that loads
ROCm's hipBLASLt or rocBLAS kernel files on Windows, the provider runs the
kit's one gate (`enginelaunch.GPUPathGate`) on each library's gfx kernel
folder. With Windows long paths off, every path the library opens, the
folder, a separator, the file and the separators the library adds itself
(one more for hipBLASLt, two for rocBLAS), must fit 259 UTF-16 code units
(`MaxLibraryPath`, research/adoption/thenoise-gpu-crash/FINDINGS.md). A
folder too deep runs only through its 8.3 name in the library's
`*_TENSILE_LIBPATH` variable, and only when that name is shorter, resolves
under the engine root's own final path to the same folder, passes no
reparse point from the root down, and fits; otherwise the launch is
refused (`ErrKernelPathTooLong`). TheNoise's `--device cuda` launch and the
model host's PyTorch engine apply it.

## Model memory

A provider host places a model's bytes in memory once and lends them,
read-only, to each engine it launches (VISION.md, 2026-10-01;
`research/model-locators/MEMORY-LENDING.md`). The shared provider kit
`go/modelfiles` implements these rules once; it composes with facade `programfiles` for authenticated files and the kit's
engine process owner. The section is provider-side data: it never reaches an
application or a contract field, and it never crosses machines.

**[INF-MS1] Fill without a file.** `Fill` creates an unnamed,
pagefile-backed section the provider host owns and places the object's
bytes in it from one source: a whole file, a STORED region of a container,
or one DEFLATE stream, decoded with Go's `compress/flate` on one core. A
stored source is read with positioned reads on at most sixteen handles,
unbuffered when its offset is a multiple of 4,096. Each reader maps a
writable view of one 16 MiB chunk, touches its pages, reads into it and
unmaps it, so page zeroing, reads and view teardown run on every reader; a
DEFLATE or decoded fill touches its one view's pages on all cores first. Pages are small pages. The
caller counts the section's memory before the fill starts. No source is extracted,
and the fill creates no file, temporary or otherwise. The whole size is
charged to commit once, at creation.

**[INF-MS2] Proof.** `Fill` takes the object's digest, `sha256:` and 64
lower-case hex digits, the digest of its uncompressed bytes that storage
reports. It hashes every byte it places: the whole object, and each
16 MiB chunk for later checks. A DEFLATE stream must give exactly the
object's length and match the member's CRC-32. Bytes whose digest differs
are `ErrDigest`; a source that cannot give them is `ErrSource`; a cancelled
fill returns the context's error. Each of these frees the section before
`Fill` returns. A digest that does not decode as 32 bytes of lower-case hex
is refused before a section exists.

**[INF-MS3] Read-only.** After the proof the provider host unmaps its
writable view and replaces its own creating handle with a duplicate holding
`SECTION_MAP_READ` and `SECTION_QUERY` only, closing the source. From then
on no writable view of the section exists and no handle in any process can
map one. The section's descriptor is the protected DACL `D:P(A;;0x5;;;OW)`:
the owner may query and map for reading, and the OWNER RIGHTS entry takes
away the owner's implicit `READ_CONTROL` and `WRITE_DAC`. Neither the
provider host nor an engine of the same account holding its loan can map
the section for writing, raise a view to read-write, or duplicate a handle
to map-write or `WRITE_DAC`. The proof made at the fill holds for the
section's lifetime. Every loan is read-only (VISION 2026-10-01); no
writable loan exists. The account stays the boundary, as for files: an
engine can copy its read-only handle into another process of the same
account, and a process holding `PROCESS_DUP_HANDLE` on the provider host
can duplicate the host's read-only handle.

**[INF-MS4] Loan.** `Lend` gives one engine an inheritable duplicate of the
section with `SECTION_MAP_READ` and `SECTION_QUERY` only. The engine
receives it at launch through supervision's handle list (abstraction-facade
CONTRACT.md FAC-P1), with the handle value and length on its command line,
and the provider host closes its copy of the duplicate once the engine has
started. The loan is a lease that ends when the engine's process tree has
exited, as supervision confirms it, or when the engine reports that it
released the section. A loan holds the section until it ends: a caller
whose engine does not start ends the loan at once with `End`.

**[INF-MS5] Free.** Sections have no warm-residency rule: a section is
freed when its last loan ends, or when its owner closes it with no loan
open, and lends nothing afterwards. The end that frees the section closes
it to new loans in the same step, so a `Lend` racing that end is refused
with `ErrReleased`. The caller passes `Fill` the release of
the `abstraction.resource` holding it took for the section's memory, and the
kit calls it exactly once: when the section is freed, or when `Fill`
refuses.

**[INF-MS6] Platforms and engines.** The kit is built on Windows. On Linux
the design is a sealed `memfd` (`F_SEAL_SHRINK`, `F_SEAL_GROW`,
`F_SEAL_WRITE`, `F_SEAL_SEAL`) that an engine maps, or opens as
`/proc/self/fd/N`; it is not built, and `Fill` there answers
`ErrUnsupported`. The PyTorch provider's engine receives its model files
as sections through the model bytes receiver (KIT-MB1..KIT-MB6,
abstraction-provider-pytorch PYTORCH-T12). The engines the model host
launches read files at their pinned versions, and the model host declares
`file` only (abstraction-provider-modelhost CONTRACT.md MODELHOST-L1).

**[INF-MS9] Fill from a storage reference.** Storage owns what a fill, its
proof, its seal and its mapping mean (storage CONTRACT.md, Content transfer,
STO-D1..STO-D6); this kit is its one implementation. A fill's source is the
storage type that says where data is: a storage `Ref` (`storage.thrift`:
store, digest, size, opaque locator). `FillRef` takes the reference and the store
that issued it. The store must find the reference's digest now: a
reference it does not find names requested bytes (a reservation `Place`
made, a download request, an inventory want) and is refused with
`ErrRequested`. The store's local binding (`storage.Local`) projects the
reference onto the file the fill reads, at the disk's rate as INF-MS1
reads; a store with no local binding is refused with `ErrSource`, since
bindings never cross machines and a remote runtime fills its own. A
provider whose resolve seam projects a reference to a region or a
compressed member passes that extent to `Fill`. The reference's digest is
a naming key: the fill proves the bytes against it as INF-MS2 does, and
through `SpanRecords` a later fill of the same object is proved by its span
record (INF-MS7) with no second whole-object hash. The download archive is
one such store (`archive.Store`, abstraction-download DL-R44): its
reference names the content-name entry or a listed file found by the hex
in its name or its recorded SHA-256, and a reader that refuses its bytes
reports it through `Refused`, which applies DL-R44's rule for differing
bytes. The PyTorch provider fills from it a model file missing or refused
where it was placed (abstraction-provider-pytorch PYTORCH-T12): local first,
then the archive, and no other ranking; a wider source selection waits for
its own design. A fill from requested bytes, reading a download's verified
stream as it arrives, is not built.

- Forwarding citation [INF-MS7] Span record. See the [canonical requirement](https://github.com/openabstractions/abstraction-storage/blob/main/CONTRACT.md#model-span-records).

**[INF-MS8] Fill through a decoder.** `FillDecoded` creates a section as
`Fill` does and lets a decoder place the object's bytes in its writable view
from a STORED region of a file, with no file written. It needs
`SpanRecords`. The fill owns the proof: after the decoder returns, it
hashes every span itself. When `SpanRecords` holds the object's record, the
spans must equal the record's, and the decoder is given them and may refuse
early. Otherwise the fill hashes the whole object against its digest as
well and records the spans (INF-MS7). A decoder may leave bytes for the
hash pass to complete: it returns a function the fill calls once per span,
on several goroutines at once, and the function that call returns gets the
span's bytes in order in blocks of 256 KiB, each just before the fill
hashes it, and completes them in place without writing another span's
bytes. The hash then reads each block once while it is in cache. After the proof the writable view is dropped and the section
sealed (INF-MS3). A record of another length, bytes of another digest, a
decoder's error and a cancelled fill free the section, as INF-MS2 does. A
proven first fill whose record cannot be written returns its section with
no error: the section's `RecordErr` wraps `ErrRecord`, the provider host
logs one line naming the object, and the next fill hashes the whole object
again (INF-MS7).
A decoder reads the region through `RegionReader`, one per goroutine: the
unbuffered reader a stored fill uses (INF-MS1), so the file cache keeps no
copy of the bytes.

**[INF-MS10] Fill from an admitted record.** Rulings 2026-11-22 §2
(amendment to loading ruling A4): proof is paid once, at admission, and
never on the load path. `SpanRecords.FillAdmitted` creates a section as
`FillDecoded` does and lets a decoder place the object's bytes in its
writable view. It takes the admitted index's span digests. When OA holds
its span record of the object (INF-MS7), the spans must equal it
(`ErrDigest`) before a section exists. When it holds none, as after a
vouched admission (INF-MP13), the section's first proof also hashes the
whole object against its digest and writes the record once it matches;
only OA's own hashing makes a record. The decoder is given the spans, and
its finish function still completes every block of every span; nothing is
hashed. The section is sealed (INF-MS3), carries the spans as its chunk
digests, and is lent at once with `Proven` false. `Prove` hashes the
section's spans one at a time through a read-only view and checks its
context between spans; the caller runs it after the loan at idle priority:
after a fill, after a borrower change, after a GPU reset (RES-G2) and on
idle passes. One proof runs at a time. `Prove` holds the section as a loan
does: an owner's close or a last loan's end during the proof frees the
section, and calls `release`, when the proof ends (INF-MS5); a proof that
ends with no loan ended and no close frees nothing. Once every span matches
the section is `Proven`. Bytes of another digest mark the section damaged
and are `ErrDigest`; a damaged section lends nothing more (`ErrDamaged`),
and its owner fills the object again and closes it, its borrowers
restarting on the new section. A decoder's error, a cancelled fill and a
refused fill free the section and call `release` once, as INF-MS8 does.
`Hold` keeps a section as a loan does until the function it returns runs:
a caller takes it before the loan, so a proof that starts after the
engine released the section still finds it (INF-MP17). A freed section
answers `ErrReleased`.

## Model bytes

An engine OA launches receives a model's bytes as a model bytes URI in the
argument where it takes a model path today (VISION.md, 2026-10-01;
`research/model-bytes/DECISION.md`). The receivers are the kit's
`go/modelbytes/oa_model_bytes.h`, a single-file C header, and
`go/modelbytes/oa_model_bytes.py`, a standard-library Python module; the
lender's side is `go/modelbytes` and `go/modelfiles`.

**[KIT-MB1] The URI.** `fd:<N>?offset=<bytes>&length=<bytes>[&sha256=<64 hex>][&lease=<M>][&kind=memory]`.
`N` is a descriptor the engine holds: a `HANDLE` value on Windows, a file
descriptor elsewhere. Numbers are decimal with no sign and no leading
zero. `offset` and `length` are required, `length` is above zero and
`offset + length` fits 64 bits. `sha256` is the digest OA proved, in lower
case. `lease` names the engine's end of the lease pipe (KIT-MB4).
`kind=memory` marks bytes OA filled into a sealed memory section. A
repeated or unknown parameter is refused. A string that does not start
with `fd:` is a path, which the receiver maps read-only.

**[KIT-MB2] The descriptor.** On Windows a `kind=memory` descriptor is a
pagefile-backed section with `SECTION_MAP_READ` and `SECTION_QUERY` only,
under the protected descriptor INF-MS3 sets. Any other descriptor is a
file-backed section or a file handle without write, append, `DELETE`,
`WRITE_DAC` or `WRITE_OWNER` access. On Linux it is a regular file or a
`memfd` opened read-only, and `kind=memory` names a `memfd` (its
`/proc/self/fd` link reads `/memfd:`) carrying the `F_SEAL_WRITE`,
`F_SEAL_GROW` and `F_SEAL_SHRINK` seals. The descriptor reaches the engine
by one of two routes: inherited at launch through the handle list
(supervision `Options.Inherit`, `os/exec`'s `AdditionalInheritedHandles`)
at the value the URI names, or duplicated into a live member of the
engine's owned job with exactly that access once the job membership and
container identity are proved (facade FAC-P4; `engineproc.Process.LendHandle`,
`modelfiles.Section.LendTo`), whose value the URI then names.

**[KIT-MB3] The receiver's checks.** `open` parses the URI, then: marks
the descriptor and the lease non-inheritable, so the engine's own children
never receive them; reads the object's type and refuses one that is no
section or file (`handle`); refuses a descriptor whose granted access
allows writing, and a `kind=memory` section to which this process can
raise a handle to `SECTION_MAP_WRITE` or `WRITE_DAC` (`writable`); refuses
a section whose backing differs from the URI's kind (`handle`); refuses
`offset + length` beyond the object's size (`size`); and maps the range
read-only from the offset rounded down to the allocation granularity. It
returns the object's first byte, its length and the digest. `read_at`
copies `n` bytes at `offset` only when `offset + n <= length` (`range`).
Every refusal closes the lease. `release` unmaps, closes the descriptor
and ends the lease, and the Python receiver refuses to unmap while a
tensor or slice still uses the view.

**[KIT-MB4] The lease.** OA creates one pipe per loan and keeps its read
end; the engine holds the write end the URI names. The receiver's
`release`, a refused `open` and the engine's exit each close it, and OA
reads end-of-file: the loan ends (`Loan.EndWhen`) and the section is freed
when its last loan ends (INF-MS5). An engine that copies the bytes to the
device releases at the end of its load; one that reads the mapping in
place keeps the lease until it frees the model. A provider lends a model's
files in the order its engine loads them, one file when the engine asks
for it. PyTorch fills the next section only after EOF confirms release of
the previous engine loan or the previous engine's exit is confirmed. It
ends that loan before admitting the next fill. The original load context
bounds the wait. A canceled load or an unconfirmed release cannot admit a
fill. A package proof can still hold and account for its own section
(INF-MP17).

**[KIT-MB5] Receivers OA ships.** Engines in OA's builds vendor
`oa_model_bytes.h` (`#define OA_MODEL_BYTES_IMPLEMENTATION` in one
translation unit). A Python engine OA launches receives
`oa_model_bytes.py` as an engine file proved and held like its script,
named in the load message with its SHA-256, and imports it only when the
digest matches. A provider gives each sandboxed engine the bytes through
the receiver and no path.

**[KIT-MB6] Conformance.** A receiver conforms when it passes the kit's
suite (`go/modelbytes`): `TestConformance` on Windows and
`TestConformancePOSIX` on Linux, each against
every receiver as a child started with the case's descriptors inherited.
On Linux the lent object is a sealed `memfd`, a write is an `mprotect`, a
reopen of `/proc/self/fd/N` for writing and a shared writable mapping, and
the wrong-type descriptor is a pipe. macOS is not run yet. On Windows: the bytes
and probes of a filled section through the mapping and through `read_at`;
an offset off every page boundary; `read_at` past the end and at offset
2^64-1 refused; a write through the mapping, a duplicate raised to
`SECTION_MAP_WRITE` and a writable view of the section each refused; the
lease ending at `release` and at exit without release; refusal of twelve
malformed URIs, a descriptor the process never received, a length past
the section, an event handle, an unsealed section, a writable section
handle, a file handle named `kind=memory`, a writable file handle and a
missing path; and the same bytes through a read-only file handle and a
plain path. A receiver an upstream engine carries passes the same suite.

**[KIT-MB7] The loan form.** An engine's model argument may instead be
`oa-loan:<N>`, `N` an inherited read handle carrying one encoded storage
`Loan` (storage CONTRACT.md STO-N4). The generated receivers of
`loan.thrift` read it: C (`abstraction-storage/c`), C++, Python and Go. They
take this kit's handle primitives as their table: `oa_handles_ops()` in
`oa_model_bytes.h`, `HANDLE_OPS` in `oa_model_bytes.py`, and
`go-core/handles` `Ops` in Go (`idl/EXCEPTIONS.md`, class E2). A `mapping`
part with backing `section` is the `kind=memory` section of KIT-MB2, one with
backing `memfd` the sealed `memfd`, and one with backing `file` a read-only
file handle or file-backed section; the checks of KIT-MB3 apply to each.
The `fd:` URI of KIT-MB1 is accepted beside `oa-loan:` in 0.9.0 and leaves
in 0.9.1. `TestLoanConformance` runs all four receivers against sealed
sections on Windows: two parts and a lease received, mapped and released,
and the refusals `wrong_type`, `document`, `writable`, `kind_absent`,
`overflow`, `duplicate`, `size` and `handle`, each closing the lease.

**[KIT-MB8] Device parts in the engine.** OA's llama.cpp
(`adopters/llamacpp`) imports each `vk_nt` device part of `weights`
(storage STO-N7) as a buffer of its Vulkan device's default buffer type,
through `ggml_backend_vk_buffer_import_win32`, which the implementation registry
answers. It points every tensor that lies wholly inside a part, at an
offset the buffer type's alignment admits and with its allocation size
inside the part, at its offset there, and does not upload it. It copies
from the `mapping` part each tensor that straddles parts, lies outside
every part, needs repacking or sits at a refused offset. A part that does
not import (another device, a wrong handle) leaves the rest of the role on
the copy path. The imported buffers carry no device address: weights are
read by shaders and never written. `--fit` still counts imported weights as
needed (open). Architect ruling 2026-11-24, 4b.

## Model residency

Model residency (`oa:residency`) owns model memory: it fills a model once,
proves it, holds it and lends it to engine providers through
`abstraction.storage/loan@1` (architect rulings 2026-11-22, Model loading
A1; 2026-11-23, A1 to A7). The kit's `go/residency` is the lender and its
transport host; `residencyd` (abstraction-provider-modelbridge
`go/cmd/residencyd`) serves it. Stage 2c lends every part as a mapping, and
the engine copies it once. Stage 2b holds a GGUF model's weights in device
memory and lends them as read-only device parts beside a file-backed
mapping (KIT-MR9, KIT-MR10; architect ruling 2026-11-24, 4).

**[KIT-MR1] The service.** `residencyd serve` answers `Borrow`, `Return`
and `Loans` on the shared identity-bound transport at the per-account
endpoint `residency`, for programs of its own account. A peer whose
identity the transport could not obtain is `caller_unavailable`, one below
the Program proof is `identity_required`, and another account's program
reads `not_permitted`. A borrow that accepts no `mapping` is
`no_acceptable_delivery`: every loan carries a mapping part of each role,
and device parts come beside the weights mapping (KIT-MR9).

**[KIT-MR2] A holding.** One holding stands per storage manifest id, with
one section per lent entry by manifest role: `weights`, `projector`,
`weights.config` and `template`. `residencyd` binds the manifest through
the local stores' projection (MODELBRIDGE-L19); an entry with no published
digest is refused, and no path leaves the lender. A part an admitted OA
package holds is filled from the package and proved after the loan
(INF-MP17, INF-MS10); every other part is filled from its file, region or
DEFLATE member and proved at the fill (INF-MS1, INF-MS2, INF-MS7). Parts
fill one at a time. A model's sections are counted in one
`abstraction.resource` lease on `memory`, taken before their fills and
released when the last of them is freed (`--hold memory`, `AcquireFree`,
KIT-MR14).

**[KIT-MR3] Residence.** The holding keeps each section with
`Section.Hold` (INF-MS10). The end of its last loan then frees nothing, and
a restarted engine borrows the model again with no fill. The holding is
given up when one of its resource leases ends, when a part fails its
proof, when its device is lost (KIT-MR11), and when the lender closes. Its sections then lend nothing more and are
freed at their last loan's end (INF-MS5), and the next borrow fills the
model again.

**[KIT-MR4] Borrow.** A borrow is checked in this order. `invalid`: a model
that is no `sha256:` and 64 lower-case hex digits, a launch outside 1 to 128
characters or with a control character, 0 or more than 4 accepted
deliveries, more than 7 device types. `not_permitted`: the caller lacks
`abstraction.storage/borrow` on `model:<manifest id>` (KIT-MR7).
`no_acceptable_delivery`: `mapping` is not accepted. `unavailable`: the
borrowing process cannot be reached, or the model cannot be filled or lent.
`unknown_model`: no store publishes the manifest. `busy`: the caller's
deadline passes while the holding fills or is re-checked (KIT-MR11); the
fill or re-check goes on. A borrower that
arrives during a fill waits for it, and every borrower of one model is lent
from its one holding.

**[KIT-MR5] The handles.** The lender opens the borrowing process with
`PROCESS_DUP_HANDLE` by the process id the transport bound to the call,
whose process handle the binding holds for the call, and checks its
creation time. It duplicates each part's section there with
`SECTION_MAP_READ` and `SECTION_QUERY` only, each device export of
KIT-MR9 with `DUPLICATE_SAME_ACCESS`, and one lease pipe's write end
(KIT-MB4) with `FILE_GENERIC_WRITE`, all non-inheritable. The borrower
passes them to the engine through supervision's handle list. A lent part
carries `delivery` `mapping`, `backing` `section`, `offset` 0 and `writable`
false. The loan carries `residence` `memory`, and `proven` true once every
section is proven. A borrow that fails after a duplicate closes every
duplicate it placed.

**[KIT-MR6] The ledger.** A loan ends when its lease pipe reads end-of-file
(the engine released it or exited) and at `Return`. Only the borrowing
program returns its loan; another program's `Return` is `not_permitted`.
`Return` ends the loan's section loans at once. The lender's read end of
the lease pipe closes when the engine closes its end. `Loans` pages the
caller's own loans in force, oldest first, with `limit` 1 to 64. A page
also stops before a loan that would carry its encoded reply past one
frame (`MaxFrameBytes`, 1 MiB): it then carries fewer loans, reads
`complete` false and names its continuation. Asserted by
`TestLoansPagesStayInsideOneFrame`. A
continuation names a page position the lender keeps for its caller, the
latest 4,096 of them; one it does not keep, or another program's, is
`invalid`.

A `lend@2` loan carries its ended pipe (storage STO-L11): the lender keeps
the only write end and places the read end in the caller's process alone.
A loan the ledger ends gets the cause byte `r`, then end of file. A lender
whose proof finds a lent object's bytes other than its digest ends every
loan of that object in its ledger, whether or not its borrowers could be
asked to yield. It writes the cause byte `d` to each loan's `ended` pipe and
closes it, and asks the borrowers through `YieldBorrowers` when a resource
service is present (`TestTheEndedPipeTellsTheCallerWhyItsLoanEnded`).
A lender that answers `already_lent` places a new duplicate of that loan's
existing `ended` read end in the caller; one loan has one ended pipe.

**[KIT-MR7] The borrow right.** `abstraction.storage/borrow` on resource
`model:<manifest id>` is in the compiled rights catalogue
(abstraction-facade `go/grants`, storage `RIGHTS.json`), declared by
abstraction-storage `BorrowAction`. The runtime installs exact model rules
for OA's shipped engine providers from current local inventory. `residencyd`
checks the configured `--borrower-program` and its running image, then asks
Rights as the designated enforcer for the authenticated borrower. Before it
duplicates handles it rechecks the current manifest and obtains a fresh
outcome. An absent Rights listener gives `unavailable` and `residencyd`
logs the absence. An `unavailable` reply from a live service can start one
connection-ready retry within the caller's deadline.
The default programs are `modelhostd` and `pytorchd` beside `residencyd`.
A shared interpreter (identity `SharedInterpreterProgram`) is refused as a
borrower program, since every
script it runs would borrow. An application never borrows.

**[KIT-MR8] Platforms.** The lender is built on Windows. On Linux it
compiles and every borrow reads `unavailable`: `modelfiles` builds no
sealed `memfd` (INF-MS6), and the identity-bound transport carries no
descriptors to place one in the borrower.

**[KIT-MR9] Device holdings.** The lender gives a model a device form when
its `weights` entry is GGUF, held as a plain file or a STORED region on a
local volume, `residencyd` serves with `--hold card:<n>`, and the borrow
that starts the holding's fill lists `device` in `accepts` and `vk_nt` in
`devices`. The weights' mapping part has `backing` `file`: a read-only
file-backed section of the model file, which the lender holds open with
`FILE_SHARE_READ` alone for the holding's life, so no process writes,
renames or deletes it; the section's DACL grants OWNER RIGHTS map-read and
query alone, and the borrower receives it with `SECTION_MAP_READ` and
`SECTION_QUERY`, its `offset` the region's offset in the file. A file that
refuses the share-deny open, lies on a network share or is no GGUF gets no
device form, and every other loan is stage 2c's. The device is the Vulkan
device of the adapter the resource service names `card:<n>`, matched by
LUID (`CardAdapter`; on Windows `card:0` is the hardware adapter DXGI
describes with the most GPU-visible memory, RES-T2). The lender reads the
GGUF tensor table's data offsets (gguf `ReadTensors`) and packs whole
tensors in file order into allocations of at most the device's
`maxMemoryAllocationSize` (`PackTensors`); a tensor larger than one
allocation gets no device part, the header and metadata stay in the
mapping alone, and a loan carries at most 128 parts, so device parts past
that bound are left to the mapping. One pass fills the allocations from the
file through the staging buffer and hashes the object's digest, which must
equal the published digest or the model gets no device form, each 64 MiB
chunk's digest (KIT-MR11) and each part's digest. The fill reads each piece
of the file once, into its own buffer, and uploads and hashes that buffer:
the bytes uploaded are the bytes hashed. It reads a piece through a view of
the held section made for that piece alone, prefetched and unmapped after,
and through the unbuffered region reader where the system refuses the view
or the prefetch; a page the disk does not give is that piece's read error,
naming the file and the offset. Each allocation is made as the fill runs,
and a part is read once its own allocation is made. A loan of a device
holding carries the weights mapping and one part per allocation with
`delivery` `device`, `device` `vk_nt`, no `backing`, `offset` and `length`
in the role's coordinates, `writable` false and the digest of its own
bytes, and `residence` `device`; a borrower that accepts no `device`
receives the mapping alone. Each export is placed in the borrower with
`DUPLICATE_SAME_ACCESS` (KIT-MR5). One `card:<n>` lease per model counts
its allocations; its sections count as KIT-MR2 states. A device holding is
freed once it is given up and its last loan has ended: its allocations, its
held file and its card lease. Asserted by
`TestADeviceHoldingLendsTheFileMappingAndReadOnlyDeviceParts`,
`TestAModelWithNoTensorTableIsLentFromMemory`,
`TestAFileOpenForWritingGetsNoDeviceForm`,
`TestAPartIsReadOnceItsOwnAllocationIsMade`,
`TestALaterAllocationTheCardRefusesEndsTheFillAndLendsFromMemory`,
`TestAPageTheDiskDoesNotGiveIsThePiecesReadError` and, on the GPU with
`OA_LIVE_VULKAN=1`, residencyd's
`TestLiveDeviceHoldingLendsReadOnlyDevicePartsAndRepairsDamage`.

A `lend@2` borrower whose `accepts` lists `promise` is lent a recorded
object on a file with a change journal once every allocation is made
(storage STO-L10). Each allocation still filling is a `promise` part with
its role object's digest and a ready pipe. The lender writes the ready byte
when the allocation's spans have matched the record, and `p` on the loan's
ended pipe once every promise part has. Bytes other than the record's end
the loan with `d`. Any other failure closes the waiting ready pipes with no
byte and gives the holding up, at its placement when the fill ends first.
A borrower that does not accept `promise` is lent once the fill has ended.
A promise part lies in a fresh allocation, which Windows hands out zeroed;
a lender that reuses an allocation for one zeroes it before the loan.
Asserted by `TestAPromisePartCarriesItsRoleObjectsDigest`,
`TestAPromiseWhoseFillDiffersFromItsRecordEndsAsDamaged` and
`TestAFillThatFailsWhileTheSectionsArePlacedIsNeverPlaced`.

**[KIT-MR10] Device parts are read only.** A read-only import of an
exported allocation uses the exporter's memory (`research/loans-2b/README.md`),
and architect ruling 2026-11-24, 4c's shared branch applies: every
device part is read only. Allocations are exported with `dwAccess`
`GENERIC_READ` under the DACL above, every device part carries `writable`
false, and every admitted borrower that accepts `device` and `vk_nt`
receives them. No writable device handle exists in any process. `Borrow`
carries no engine-identity argument; the lender decides from the
borrower's verified identity (KIT-MR12).

**[KIT-MR11] Chunks and the re-check.** A device holding's integrity unit
is a chunk: `ChunkBytes` (64 MiB) of the role's object from its byte 0, the
last one short. A chunk that spans two allocations is read from both. The
fill takes each chunk's sha256 from the bytes it uploads, in the one pass
that proves the object and each device part: the lender writes the role's
bytes in order to one `ChunkHasher`, the header and the bytes outside every
part from the file and each part's bytes as `vulkan` `Device.Fill` uploads
them. A device part's digest is the sha256 of its own bytes. Reading device
memory back is one `vkCmdCopyBuffer` of at most 64 MiB from the allocation
into a host-visible, host-cached 64 MiB staging buffer kept per device, a
fence wait of 1 s and the hash on the CPU. A copy that takes over 250 ms
halves the device's copy size, down to 4 MiB, for fills and re-checks
alike; digests stay per 64 MiB. One copy is in flight per device. Re-check
copies run on a queue of a second family, a transfer-only one first, at the
lowest global priority the driver grants (`VK_KHR_global_priority` or
`VK_EXT_global_priority`, `LOW`). A fence that does not signal within 1 s,
or `VK_ERROR_DEVICE_LOST`, fails the call: the device takes no further
copy, nothing retries, and the lender gives the holding up. After a GPU
reset (RES-G2) a lost device gives the holding up, and the next borrow
refills and proves it; a device that survived the reset gets a full
re-check before its next loan. A failed chunk marks the holding damaged
(`modelfiles.ErrDamaged`): new borrows wait for the repair (`busy` past
the caller's deadline, KIT-MR4), the chunk refills from the held file and
is proved again by reading it back, and the lender then calls
`YieldBorrowers` on the holding's card lease with reason `damaged`; a
chunk that stays damaged gives the holding up. No loan is made from a
holding with an unverified chunk (architect ruling 2026-11-24, 4d).
`residencyd` with `--hold card:<n>` hears resets through the kit's GPU
fault handling (`gpufault`, RES-G1, RES-G2), which asks the lender to
re-check (`Lender.GPUReset`); a re-check or fill whose copy reads
`ErrDeviceGone` gives up every holding on that device and closes it, and
the next fill opens the adapter again. Asserted by
`TestChunkHasherHashesRoleChunksAcrossWrites`,
`TestACopyOver250msHalvesTheCopySizeDownTo4MiB`,
`TestAResetRechecksAndADamagedChunkIsRefilled`,
`TestALostDeviceGivesTheHoldingUpAndTheBorrowRefills` and, on the GPU with
`OA_LIVE_VULKAN=1`, `TestLiveFillExportImportReadBack` and residencyd's
`TestLiveDeviceHoldingLendsReadOnlyDevicePartsAndRepairsDamage`, whose
test hook flips one byte of an allocation.

**Device memory** comes from the kit's `go/residency/vulkan`, built on
64-bit Windows; elsewhere every call answers `errors.ErrUnsupported`
(architect ruling 2026-11-24, 4e). It calls `vulkan-1.dll`, loaded from
System32 alone (`LOAD_LIBRARY_SEARCH_SYSTEM32`), through `syscall`, with no
cgo and no third-party binding. Every structure a call reads, and each
structure on its `pNext` chain, is pinned with `runtime.Pinner` for that
call; `TestStructuresMatchTheCLayout` pins their sizes and offsets to the C
headers. `Open` takes the adapter by LUID (`PhysicalDevices` lists them). An
allocation is one dedicated exportable `OPAQUE_WIN32` allocation of the
first `DEVICE_LOCAL` memory type its buffer allows, at most the device's
`maxMemoryAllocationSize`. Its export carries `GENERIC_READ` under a DACL
that grants OWNER RIGHTS `GENERIC_READ` alone, so no handle to the
allocation gains more access by duplication; with the default DACL the
Radeon 8060S driver let `DuplicateHandle` raise a `GENERIC_READ` export to
`GENERIC_ALL`. The lender keeps the export handle for the allocation's life
and places it in a borrower with `DuplicateHandle` and
`DUPLICATE_SAME_ACCESS`, non-inheritable. Nothing in production imports;
the live test's child process imports as a borrower would, reads the bytes
back and finds that its GPU write through the import leaves the
exporter's bytes unchanged.

**[KIT-MR12] The borrower's signature.** At each `Borrow` from a program of
KIT-MR7, before asking Rights to decide, the lender verifies the borrowing
process's image with Authenticode (identity `VerifyHeldFile`). The image's
signer (O, CN, C, serialNumber and jurisdiction) MUST equal the signer of
the lender's own image, and its signed OriginalFilename MUST be the file
name of the matching `--borrower-program`. A missing signature, an
untrusted chain, a catalog signature and a mismatch read `not_permitted`
with detail `borrower signature`. The verified file is the running image.
The lender names the image by its file object (`QueryFullProcessImageName`,
which follows a rename), opens that file sharing reading only, and requires
the image's name read again to be the held handle's final path; the held
file's name cannot change while it is held. It then opens the process's
image name (`ProcessImageFileName`, the name the process was started by)
and requires its volume serial number and file id to equal the held
file's. A file it cannot open or match reads `not_permitted`. An outcome is
remembered by the held file's identity `FileStamp` (volume serial number,
file id, size, last-write and change times), the latest 64 of them. When
the lender's own image carries no signature (a developer build), it admits
a borrower program by path and writes one log record per borrower program
per start, at its first borrow, naming the path rule. A lender whose own
signature cannot be read, or is refused, admits no borrower. Installer
builds are signed, and the path rule never runs in an installed product.
Per-user and per-machine installs take the same check. Stated limit: a
program of the same account can also replace `residencyd` and rewrite the
rights outcome file (RIGHTS-R28); the check closes a replaced borrower
beside a signed lender (architect ruling 2026-11-24, R2). Asserted by
`TestSignatureAdmitsOnlyResidencydsPublisherAsTheBorrowerProgram`,
`TestTheLendersOwnSignatureChoosesTheRule`,
`TestTheSignatureRuleRefusesWhatItCannotVerifyAndLogsThePathRuleOnce`,
`TestHeldImageIsTheFileTheBorrowerRuns`,
`TestAnUnsignedLenderAdmitsByPathAndLogsOnce`, and with `oa_identitytest`
`TestASignedBorrowerIsLentAndAnUnsignedCopyIsRefused` and
`TestABorrowerReplacedWhileItRunsIsRefused`.

**[KIT-MR13] Loan limits.** One borrower program holds at most
`MaxLoansPerProgram` (64, one `Loans` page) loans in force, and at most
`MaxLoansPerModel` (8) of one model. A loan counts from the borrow's check
until its ledger row leaves (KIT-MR6). The check runs after `not_permitted`
and before any fill; the next borrow reads `unavailable` with detail
`loan limit: 64 loans in force` or `loan limit: 8 loans of this model in
force`. Another program's loans do not count, and a `Return` or an
engine's release makes room at once. The bounds are constants (architect
ruling 2026-11-24, R3). A borrower treats the refusal as every
`unavailable`: its engine reads the model file. Asserted by
`TestALoanPastTheBorrowersLimitIsUnavailable`.

**[KIT-MR14] Lease groups.** The lender holds one `abstraction.resource`
lease per model per resource, labelled `residency: <model>`: one on
`memory` for its sections and one on `card:<n>` for its device
allocations. Each is the holding of a lease group (resource RES-L11).
After each `lent` whose borrow names a `resource_lease` (STO-N8), the
lender calls `AddBorrower` on each of the model's holding leases with that
lease and, as `borrower_program`, the borrowing program the transport
bound to the `Borrow` call. It reads no resource `Table`: the resource
service compares the program with the lease's holder under its own lock
(resource RES-L11), and a lease another program holds reads
`not_permitted` and joins no group. When a loan ends the lender calls
`RemoveBorrower` on each group the loan joined, unless another loan in
force of the same model names the same `resource_lease`. A failed group
call, a refusal or an error such as `unknown_method` from a runtime
without the group methods, writes one log line, and the loan stands.
`residencyd`'s declaration rules are `abstraction.resource/hold` and
`abstraction.resource/lend` on `memory` and on its card, and no others
(KIT-MR15); `modelhostd` names the lease the holder granted the engine it
is about to launch. Asserted by
`TestADeviceHoldingLendsTheFileMappingAndReadOnlyDeviceParts`,
`TestALeaseOfAnotherProgramJoinsNoGroupAndASharedLeaseStays` and
`TestAFailedGroupCallLeavesTheLoanStanding`.

**[KIT-MR15] Registration.** `residencyd` is the declared provider
`residency` (component `oa:residency`), which Setup declares through the
Panel ahead of `modelhost` whenever `residencyd` sits beside `modelhostd`,
and withdraws with the last of `modelhost` and `pytorch`. The declaration
names the program beside `modelhostd`, the contract
`abstraction.storage/loan@1` and the fixed endpoint `residency` of KIT-MR1;
`modelhostd` and `pytorchd` dial it with `--residency residency`. Its serve
line names `--state` the folder `residency` inside the model host's state
folder, `--hold memory`, each engine provider as `--borrower-program` and
the model host's store configurations as `--config`. `--hold` is
repeatable with at most one `memory`, which counts each model's sections,
and at most one `card:<n>`, the adapter device parts are allocated on and
counted in (KIT-MR9); a second of either kind is a usage error, exit 2.
The declaration's serve line names `--hold memory` and `--hold card:<n>`,
and its resources name `card:<n>`, where `n` is the card modelhost's
declaration holds, 0 when it names none. The runtime writes
`abstraction.resource/hold` and `abstraction.resource/lend` on `memory` and
on that card for the lender's program, with hold on `awake` as for every
card holder, and starts it as soon as the runtime serves (facade FAC-R8): it answers
`abstraction.facade/endpoint@2` `Describe` on its endpoint, loan@1 `ready`
once the resource service answers and `not_ready` with the reason before.
It stops with the runtime, at an upgrade's stop, at withdrawal and when
supervision stops relaunching it; its loans end with its process.
`residencyd` makes its state folder at every start. An idle `residencyd`
holds no model memory.

## Model packs

OA's model packs keep 16-bit float weights in an in-house exponent codec
where it loads faster than the disk, and every other tensor as it is
(VISION.md, 2026-10-01; `research/model-locators/GPU-AND-MATRIX-DECOMPRESSION.md`).
The provider kit `go/modelpack` implements these rules once. It
sits beside `modelfiles` because the provider host decodes a pack into the
section it lends to the engines it launches (INF-MS1). It moves to
`abstraction-storage` if packs become a storage object kind. The pack index
and the codec are provider-side data: they never reach an application or a
contract field.

**[INF-MP1] Pack index.** An object's packed bytes are a run of encoding
units. Its index records the object's `digest`, `sha256:` and 64 lower-case
hex digits, which binds the index to the object; its decoded `length`; for
each unit in
order, `offset` and `length` of its decoded bytes in the object,
`packed_offset` and `packed` of its stored bytes in the object's packed
bytes, and `encoding`, which is `stored`, `exp-huffman-v1`,
`exp-fixed3-v1` or `exp-ans-v1`, and for a delta unit `transform` and
`base_offset`; `base`, the base object of an index holding delta units
(INF-MP12); and `spans`:
the SHA-256, as 64 lower-case hex digits, of each `modelfiles.ChunkSize`
(16 MiB) span of the decoded bytes. These are the digests a section records
when the same object fills it (INF-MS2); the span size has one owner,
`modelfiles`. A `stored` unit holds its decoded bytes as they are. Units
carry no digest of their own: the decoder refuses a unit whose structure is
broken (INF-MP3), and the span check catches every other change, located to
16 MiB.

Span digests prove bytes only when they come from OA's own record of the
object (INF-MS7): the spans OA recorded when it hashed the object (INF-MS2,
and `Pack`, which hashes the object it packs), or the spans of an index bound
to the object's whole SHA-256 that OA has verified once. The first fill
from a pack whose spans OA has not recorded hashes the whole object against
its digest and then records the spans; later fills trust the recorded
spans. An index read from a pack alone is never proof.

A reader refuses, before it reads a unit, an index whose units do not cover
the object in order without gaps, that names another encoding, whose
`stored` unit has two sizes, whose `exp-huffman-v1` unit decodes to more
than 2 MiB or stores more than its decoded length plus 2,320 bytes (the
16-byte header and two planes' tables of 1,152 bytes), whose
`exp-fixed3-v1` unit decodes to more than 2 MiB or an odd length or stores
more than its headers, chunks and one escape per eight values (INF-MP8),
whose `exp-ans-v1` unit decodes to more than 2 MiB or an odd length or
stores more than its decoded length plus its 16-byte header (INF-MP11),
or span digests that are malformed or not one per span (`ErrCorrupt`).

**[INF-MP2] Choice per unit.** The packer encodes only the bytes of tensors
whose type is `BF16` or `F16`, as safetensors and GGUF name them, in the
encodings whose measured aggregate decode rate for that type exceeds the
measured read rate of the volume holding the pack: `exp-huffman-v1` for
`BF16` and `F16`, each judged by its own rate, and `exp-fixed3-v1` for
`BF16`. With no measured disk rate nothing is encoded. Such a tensor is cut
into units of 512 KiB from its start. Each unit is tried in every such
encoding, and an encoding counts only where the encoded unit is at most 97
percent of its decoded length. The unit takes the encoding with the
shortest expected load, the larger of its stored bytes over the disk rate
and its decoded bytes over the encoding's decode rate, against its decoded
bytes over the disk rate for `stored`; on a tie the smaller encoding. The
expected load is a heuristic from aggregate rates: it orders the encodings
of one unit and predicts no fill's time. The fixed code wins where `exp-huffman-v1` would wait on its decode (few
cores), and `exp-huffman-v1` where its decode keeps up with the disk.
Quantised tensors, `F32`, every other type and the bytes between tensors
are `stored`, in units of at most 16 MiB. The codec refuses any other type, an odd byte count, an empty unit
and a unit over 2 MiB (`ErrDType`). The packer decodes every encoded unit
before writing it and refuses the pack when the unit does not decode to its
bytes (`ErrCorrupt`).

A machine makes its packs when it stages a model, with its own measured
rates. A pack moved to another machine stays valid there and decodes to the
same bytes; that machine may repack it with its local rates.

**[INF-MP3] The `exp-huffman-v1` unit.** Each little-endian 16-bit value
is rotated left by one bit. Its high byte is then a BF16 value's exponent,
or an F16 value's exponent and three highest mantissa bits; its low byte is
the remaining mantissa bits and the sign. The unit is a 16-byte header and
two byte planes: high bytes, then low bytes. The header holds the format
version 1, the type (1 `BF16`, 2 `F16`), each plane's mode (0 raw, 1
Huffman, 2 constant), the value count and each plane's length, the four
numbers little-endian 32-bit. A raw plane is one byte per value; a constant
plane is one byte. A Huffman plane is 128 bytes of code lengths, two 4-bit
lengths per byte for symbols 0 to 255, then 256 little-endian 32-bit
substream end offsets, then the substreams. The code is canonical
(RFC 1951 §3.2.2), complete, of at least two symbols and at most 12 bits
per code. Substream `t` holds the symbols of value quads `t`, `t+256`,
`t+512` and so on, four symbols per quad and fewer in the unit's last
quad. Each substream starts on a byte and holds its codes least
significant bit first; its recorded end offset follows the byte that holds
its last bit. A decoder can start at any substream. A plane is coded only
where its code saves at least 3 percent of the plane. A unit whose bytes
contradict this layout is refused (`ErrCorrupt`).

**[INF-MP4] Decoding into memory.** `Unpack` reads each unit with one
positioned read and decodes it straight into its place in the caller's
memory, the writable view of the section a provider host fills; it creates
no file, temporary or otherwise. The caller passes the span digests apart
from the index, taken from OA's record of the object (INF-MP1). Once every
unit covering a span is decoded, `Unpack` checks that span's SHA-256
against them. A first fill from a pack whose spans OA has not recorded
passes the index's spans and counts the bytes as proven only after the
whole object's SHA-256 matches its digest. A truncated pack, a malformed
unit, or span digests of the wrong count or form are `ErrCorrupt`, a span
of other bytes is `modelfiles.ErrDigest`, and a cancelled context returns
its error; after any refusal the caller discards the memory. Units decode
on several goroutines, and the bytes equal those of one goroutine.

**[INF-MP5] Built and not built.** The decoders run on the CPU in Go's
standard library, and an NPU decodes `exp-fixed3-v1` units inside a fill
(INF-MP10). A GPU decoder of the same bytes follows once the owner
schedules each GPU run. `Pack` and `WriteZip` take the rates as inputs;
`MeasureRates` measures them (INF-MP9). No model host or bridge binds an
archive yet: STORED file entries are regions a container inventory already
lists, and a binding of the packed kind follows with the first engine that
reads a section. `exp-ans-v1` units (INF-MP11) decode wherever a pack is
read; `Pack` writes them as delta units (INF-MP12) and not for plain
weights, where `exp-huffman-v1` stays the default (`ANS.md`). The NAS
shared store, which will hold bases for their deltas, is not built
(`research/model-locators/MODEL-ARCHIVE.md`).

**[INF-MP6] The OA model archive.** A pack and a model archive are one
format: one zip layer (DECISION.md §7 rule 9;
`research/model-locators/MODEL-ARCHIVE.md` §4) of STORED entries. The first
entry is `oa-archive.json`, the index: format `oa-model-archive`, version 1,
and for each file its slash-separated relative `path`, its zip `entry`, its
weight `format` (`safetensors` or `gguf`) when it is one, its pack `index`
(INF-MP1: object digest, length, units, span digests), and for a weight file
its tensor table: name, dtype, shape, decoded offset and length, the tensor's
SHA-256, and for BF16 and F16 tensors the dtype-normalised digest. That
digest is the SHA-256 of the tensor's values widened exactly to
little-endian F32, a NaN's payload and sign bits carried over unquieted, and
it compares values bit for bit: `-0` and `+0` differ. It covers the values
alone; a deduplication by it also matches the shape. It is compared only
with other dtype-normalised digests, never with a tensor's SHA-256. Then
one entry per file, in index order, its data on a 64 KiB boundary padded
through a zipalign extra field (ID `0xD935`) in the local header only. The
extra field stays under 65,536 bytes: where the padding would pass that,
the excess, at most the field's 6 to 26 fixed bytes, goes as zero bytes
before the local header, which readers find through the central directory. A file whose units all stay stored is
written under its own path, and every zip tool extracts it as the file; a
file with an encoded unit is written as `<path>.oa-units`. Paths are
relative, slash-separated UTF-8 that Windows, macOS and Linux extract as
written: no empty, `.` or `..` element; no backslash, colon, control
character or any of `<>"|?*`; no element ending in a dot or a space; no
element named, before its first dot, `CON`, `PRN`, `AUX`, `NUL`, `CONIN$`,
`CONOUT$`, `COM0` to `COM9`, `LPT0` to `LPT9`, or `COM` or `LPT` followed
by `¹`, `²` or `³`, in any letter case. Every path and entry name is
unique in any letter case. The archive's own zip writer writes Zip64 fields where a size,
an offset or the entry count needs them. `WriteZip` encodes each file twice,
first to learn its entry's size and CRC-32 and the index that precedes the
entries, refuses the archive if the two encodings differ, and gives each
weight file's span record to `SpanRecords` (INF-MS7). An archive from a
mirror or a peer is untrusted input (rulings 2026-11-22 §2, Security).
`ReadZip` reads the zip layer with OA's own reader, which accepts exactly the
subset the writer writes: an end record that is the file's last 22 bytes,
with no comment and one disk; where any of its fields holds the Zip64
marker, a Zip64 end record of 56 bytes and its locator just before the end
record, naming disk 0 of 1 and agreeing with every end-record field that is
not a marker; a central directory of at most 64 MiB ending where the end
records start and holding exactly the counted entries; entries with method
STORED, one size, no flag but UTF-8 (no encryption, strong encryption, data
descriptor or masked header), disk 0, extra fields inside their entry with
no ID twice, and a Zip64 field exactly where a field holds its marker,
holding exactly the marked fields; local headers equal to their central
entries in name, flags, method, CRC-32 and sizes, with Zip64 sizes in both
or in neither; the index as the first entry, at the archive's first byte;
and entries in offset order, none overlapping, with at most 26 zero bytes
between one entry's data and the next local header (the writer's padding
excess) and none before the central directory. It refuses every other
archive (`ErrCorrupt`). `ReadZip` then accepts an archive whose index is at
most 64 MiB, matches its CRC-32, is of this format and version, parses as
one JSON object with no unknown field and names every other entry once;
whose entry names, and whose paths and entry names, are unique in any letter
case; whose files have such paths, the entry their units call for, data on
the 64 KiB boundary, an index whole by INF-MP1 that uses exactly the entry's
bytes, and tensors inside the file (`ErrCorrupt`); it reads no file's data.
It reports the archive's size and the SHA-256 of its index entry's bytes,
which admission binds (INF-MP13). Go's `archive/zip`, bsdtar (`tar`)
and PowerShell's `Expand-Archive` list such an archive and extract every
file entry, Zip64 fields included.

**[INF-MP7] Fill from an archive.** `FillZip` needs OA's span records and
refuses without them. It reads and checks the whole index (INF-MP6) and
refuses an archive holding no file of the object's digest
(`modelfiles.ErrDigest`) before a section exists or a unit is read. It then
fills a section through `FillDecoded` (INF-MS8): each goroutine reads units
through its own `RegionReader`, one positioned read per unit, and decodes
them straight into the section. An `exp-fixed3-v1` unit is decoded with
each escaped value at exponent `b + 7`, which no value inside its chunk's
window has, and `FillDecoded`'s hash pass applies the unit's escapes to
each block just before hashing it; the one value whose two bytes lie in two
spans takes its escape at decode. The decoder records where it found
each escape, its value's index within its chunk, in value order, and each
chunk's first escape, which equals the index the chunk header's bytes 4 to
7 hold; the pass visits those values alone and writes one only where it
carries its chunk's mark `b + 7`, so its cost follows the escapes. A wrong
or altered position list leaves an escape at its mark or a value
unpatched, and the hash refuses those bytes; the list is never trusted
beyond what the proof shows. That pass is the one check of the bytes:
against OA's record of the object when one exists, and against its whole
digest on a first fill. The fill holds each such unit's window bases,
escapes and escape positions until every span holding its bytes has been
passed, then drops them. The bound is the escapes' share: one escape per
eight values at most, one escape byte and a two-byte position each, so at
most 3/16 of the decoded size plus 5 bytes per 4,096 values for bases and
chunk starts. A hostile pack reaches that bound; Qwen2.5-1.5B at 2.94
percent escapes holds 0.7 bytes per sixteen. It
writes no file; `release` is called exactly once, as for `Fill`.

**[INF-MP8] The `exp-fixed3-v1` unit.** BF16 only. Each value's exponent
is coded in 3 fixed bits as an offset into a window of seven exponents
chosen per 4,096 values, and code 7 escapes it: ZipServ's TBE code
(https://arxiv.org/html/2603.17435), in the chunk layout measured on the
NPU in
`GPU-AND-MATRIX-DECOMPRESSION.md` §12.2. A unit is a 64-byte header
(format version 1, type 1 `BF16`, then the value count and the escape
count as little-endian 32-bit numbers at bytes 4 and 8, every other byte
zero), then one 5,696-byte chunk per 4,096 values, the last one padded,
then the escapes. A chunk is a 64-byte header whose first byte is the
window base `b`, at most 248, whose bytes 4 to 7 hold the index of its
first escape in the unit's escape list, the number of escapes the unit's
earlier chunks use, as a little-endian 32-bit number, and whose other bytes
are zero; three 512-byte bit planes; and 4,096 bytes of
`sign << 7 | mantissa`. A decoder can start at any chunk, and NPU tiles can
share one unit's chunks. Value
`v = 512·blk + 64·i + j` of a chunk keeps bit `p` of its code in bit `i` of
byte `64·blk + j` of plane `p`. The exponent is `b + code` for codes 0 to 6;
code 7 takes the next escape byte, in value order. The encoder picks per
chunk the window that covers the most values and refuses a unit with more
than one escape per eight values, which `Pack` then encodes as
`exp-huffman-v1` or stores (INF-MP2). A unit whose bytes contradict this
layout, whose chunk header names another escape index, or whose escapes
do not match its codes, is refused (`ErrCorrupt`).

**[INF-MP9] The pack command.** `modelpack` makes and
reads model archives (INF-MP6) from files on this machine and reaches no
service. It writes one archive of one model file, or of every file under a
folder. It reads each weight file's safetensors JSON header or GGUF tensor
table (`modelpack.ReadTensors`: names, dtypes, shapes and ranges; GGUF
tensors of type F32, F16 and BF16 by element count, every other byte left to
stored runs), maps every file read-only, and packs weight files with the
per-unit choice of INF-MP2 from `--rates` given in GB/s or from rates it
measures first (`modelpack.MeasureRates`: each encoding's decode rate on
synthetic weights in memory, and the read rate of the largest weight
file's volume through the stored fill's unbuffered reader, at most 1 GiB,
within `--seconds`, its clock started once the file is open, each reader
reading at least one 16 MiB block, and a file under 16 MiB read whole once
as one shorter block). Each measurement repeats its decodes, or reads the
file again from its start, until at least 5 ms, or a quarter of
`--seconds` when that is shorter, has passed and the clock has moved.
Every weight file's header is read before any measurement, and an empty or
invalid one refuses the run first. Weight files under 64 MiB in all, none of them
16 MiB, are packed without a measurement, every unit stored, and the run
says so: such an input loads in tens of milliseconds, an encoding would
save a few, and the measurement takes `--seconds`. A measured rate that is
not positive and finite fails the run (exit 1). `measure` on a file under
16 MiB reads it whole once. Every other file is stored as it is. Weight files are
`.safetensors`, `.sft` and `.gguf`; a pickle (`.pth`, `.pt`, `.ckpt`, `.bin`,
`.pkl`, `.pickle`) refuses the whole run before anything is written. The
span record of each weight file is written only into a folder `--records`
names (INF-MS7); the provider host's own first fill records it otherwise.
`info` prints each file's digest, size, bytes kept, and units per encoding;
`verify` decodes every file in memory, checks every span and every file's
digest against the index, and that the archive holds the object `--digest`
names, and writes nothing; `restore` writes the original files byte for
byte, checked as they are written (`modelpack.RestoreFile` and `Restore`):
one file to the path given, several into a folder that must be absent or
empty. No command overwrites a file. The archive `pack` writes and each
file `restore` writes go under a temporary name in the target's folder and
are renamed to the target at the end without replacing anything: Windows
`MoveFileEx` with zero flags on the same volume, Linux `renameat2` with
`RENAME_NOREPLACE`, macOS `renamex_np` with `RENAME_EXCL`, and on other systems,
or where the filesystem refuses that flag, a hard link and then removal of
the temporary name. The target never holds part of a file, and the temporary
file is removed on any failure. A restore that fails removes every file and folder it made. Exit
status 0 done, 1 a file could not be read or written, 2 usage, 3 refused (a
pickle, a weight file that is not safetensors or GGUF, an archive that fails
verification, an output path where something already stands).

**[INF-MP10] A device beside the CPU.** `FillZipWith` takes an optional
`modelpack.FixedDevice`, a batch decoder of `exp-fixed3-v1` units such as
the NPU decoder in `npudecode`. A batch is a fixed number of
slots of `FixedSlot` bytes (397,376, the largest unit of 512 KiB); the
device decodes each slot's 64 chunks with every value's exponent `b +
code`, so an escaped value leaves at `b + 7` as the fused CPU decode leaves
it. A fill uses the device when the archive file holds units of at most
512 KiB in that encoding, the device reports no error, and no other fill
holds it; otherwise the CPU decodes every unit. Helpers read each batch's
units into a free buffer set and check each one on the CPU as the decoder
checks it, header, window bases, escape indexes and escape count included,
recording its escape positions as the decoder does, before the device
runs; a unit that fails is refused (`ErrCorrupt`) as on
the CPU. While the device decodes one batch the helpers read the next and
copy the previous one into the section; the CPU workers decode every other
unit meanwhile. Escapes stay in the hash pass (INF-MP7), and the one value
split across two spans takes its escape when copied. The proof is the
fill's, unchanged: every span is hashed against OA's record or the whole
digest (INF-MS8), and nothing the device writes counts until it passes.
A device error, a timeout included, hands that batch and every later one
to the CPU, which reads and decodes them again; the error is reported
(`FillReport.DeviceErr`) and logged, and the device refuses every later
run. When the proof refuses a fill the device took part in, the fill runs
once more on the CPU alone; if that fill is proven the device is
distrusted for the life of the process. An archive rewritten between the
two fills can distrust a healthy device that way; that cost is accepted.
`release` is called once either way. `FillReport` gives units per decoder,
device runs, the decode phase's time and the time spent in device runs.
A device is used only after `CheckFixedDevice`, its self-test, decoded
known units with escapes and a padded chunk in every slot of every buffer
set bit-exact against the CPU decode. `npudecode.Open` runs it before it
returns a device. The kit is trusted for code: whatever can write a kit
file runs code in the provider host. `npudecode` therefore refuses any kit
file, `kit.json` included, that identity ID-D2 refuses
(`trustedpath.CheckFile` with `MachineOwners()` and `Account`): a file or
a folder above it up to the volume root owned by anyone but SYSTEM,
Administrators, TrustedInstaller or this account; a right for anyone else
to change, delete or re-permission the file, or to delete, rename or
re-permission a folder on its path; or a reparse point (link, junction or
mount point) anywhere on the path. A kit an installer placed under Program
Files passes, as does one this account built in a folder whose whole path
passes. ID-D2 covers the link and junction checks; it does not compare the
path a handle resolves to, so `npudecode` also refuses a kit file whose
open handle's final path is not its own (a mapped or substituted drive).
It reads `oa_npu_decode.dll`, the design files and
`fixed3.json` through handles that deny writes, checks each against the
SHA-256 `kit.json` pins (and `kit.json` against a pin the caller holds, when
given), and loads the shim by its absolute path with `LoadLibraryEx` and
`LOAD_LIBRARY_SEARCH_SYSTEM32` while its handle is still open, so the
library loaded is the one checked and its imports come from System32. It
refuses to load anything while `XRT_INI_PATH` or `XILINX_XRT` is set or an
`xrt.ini` stands in the working directory or beside the executable, since
XRT reads plugins from that configuration (`ErrXRTConfig`). The shim's four
calls (query, open, decode, close) catch every exception and reach the NPU
driver's `xrt_coreutil.dll` (XRT, Apache-2.0) through `syscall`. The
design's `fixed3.json` must name modelpack's slot and unit sizes. The
decoder runs one batch at a time with a time limit (500 ms; a batch of 64
units takes about 1.2 ms), aborts a run that exceeds it, and never frees
the buffers of a run that timed out. `Close` waits until no fill holds the
device, then frees it, and no fill can claim it after. It is Windows only;
elsewhere `Open` reports `errors.ErrUnsupported`. The design's sources and build scripts
are in `npudecode/native`; built files stay outside OA's trees until the
owner decides they ship (`research/security-reviews/npu-toolchain-iron-1.4.3.md`
condition 5). Measured in
`research/model-locators/GPU-AND-MATRIX-DECOMPRESSION.md` §14. A fill with
a `DeviceChoice` decides per fill whether the device decodes (INF-MP14). No
provider host passes a device yet, since none fills from an archive.

**[INF-MP11] The `exp-ans-v1` unit.** OA's own static rANS coder
(VISION 2026-10-02; `research/model-locators/ANS.md`), after Duda's
asymmetric numeral systems, Giesen's `ryg_rans` and his interleaved
coders; no third-party code. A unit cuts its 16-bit values into two byte
planes. It is a 16-byte header (format version 1; the layout; the high and
the low plane's modes; then the value count and the two planes' sizes as
little-endian 32-bit numbers at bytes 4, 8 and 12), the high plane and the
low plane. Layout 1 (`BF16`) and 2 (`F16`) rotate each value left by one
bit, as `exp-huffman-v1` does, so the high plane of BF16 is the exponent.
Layout 3 holds a delta's 16-bit words against a base, high and low bytes
as they are, and needs the unit's base values to decode. A plane is raw
(mode 0), one byte for every value (2), rANS with one table (3), or, in
layout 3 only, rANS with one table per context (4), where a value's context
is its base value's BF16 exponent minus the plane's window start, clamped to
the window's contexts, at most 32. A table gives each present byte a
frequency out of 4,096, written as unsigned varints: for each present byte
the count of absent bytes before it and its frequency minus one, then the
count of absent bytes to the end; a context no value falls in has an empty
table. The stream is little-endian 16-bit words: four 32-bit states, low
word first, then the words the states read when they fall below 2^16. Value
i is coded with state i mod 4, each state in [2^16, 2^32), and every state
returns to 2^16 at the end. A plane is coded only where that saves 3
percent of it. A unit whose layout, mode, sizes or tables contradict this,
whose stream runs out or ends with a state other than 2^16 or with words
left, or a layout-3 unit decoded without a base of its length, is refused
(`ErrCorrupt`). A changed raw plane decodes to other bytes, which the span
check refuses as for every unit.

**[INF-MP12] Delta units against a base.** VISION 2026-10-02;
`research/model-locators/DELTA.md`, `ANS.md`. A fine-tune's unit may be
stored as a delta against the same values of a base object: the
`int-diff-v1` transform takes each BF16 value's order-preserving key (the
sign bit flipped for a positive value, every bit for a negative one) minus
the base value's key, modulo 2^16, zig-zag coded, and codes the words as an
`exp-ans-v1` unit in its delta layout, under contexts from the base values'
exponents (INF-MP11). The decoder undoes the difference as it joins the
planes. The index names the base once per file, `base` with its `digest` and
`length`, one level deep, and each delta unit its `transform`
(`int-diff-v1`) and `base_offset`, the decoded offset of its `length` bytes
in the base (any byte; tensors need not be aligned). A reader refuses
(`ErrCorrupt`) a delta unit with another transform or encoding, an odd
length, bytes outside the base, or no base in its index; an index whose base
digest is malformed or whose length is not positive; a base offset on a unit
with no transform; and a base named by an index that holds no delta unit.
`PackDelta`, and `WriteZip` for a source that names a `DeltaBase`, tries each
unit of a BF16 tensor the base holds by the same name, dtype and length as a
delta and keeps it where it is smaller than the unit's other choice and saves
3 percent; a delta is chosen for disk and download size. Every delta unit is
decoded against its base before it is written. The base must be a proven
object before any delta unit decodes. `UnpackWithBase`, `RestoreWithBase` and
`RestoreFileWithBase` take a `ProvenBase`, which `ProveBase` makes by hashing
the whole base once and retaining the caller's byte slice without copying it.
This is a borrowed in-process value, not an owned immutable snapshot: its
caller must keep the backing storage alive and unchanged through every alias,
from entry to `ProveBase` until every operation using the result has returned.
That includes calls using copied `ProvenBase` values concurrently. The digest
is not rechecked as bytes are read. Mutating the source after proof violates
this precondition and can stale the identity claim, even when changed bytes
are outside the delta units' read set and the fine-tune output remains
correct. `FillZipWith` takes the base's section in
`FillOptions.Base`, proved when it was filled (INF-MS2, INF-MS8). Before a
section is made or a unit read, a delta object with no base is refused
(`ErrBase`), and one whose base is another object by digest or length is
refused (`modelfiles.ErrDigest`). The fill reads the base section through a
loan of its own, mapped read-only, so the base stays in memory until the last
delta unit is read; the loan's end frees a base no engine holds, as any
section is freed at its last loan's end (INF-MS5). A caller that uses the
base section after a fill, or fills further deltas from it, therefore keeps a
loan of its own on that section for as long as it does; nothing else keeps it
until the residency broker owns base residency. The fine-tune is proved as
every fill is: span by span against OA's record of it, or whole against its
digest on a first fill. A base matching the index's digest but differing from
the base used when packing can still produce the same fine-tune when those
differences are outside the delta units' read set. When referenced bytes
change decoded output, the trusted fine-tune proof refuses it; changed base
exponent contexts may cause `DecodeDelta` to refuse earlier with `ErrCorrupt`
naming both causes ("or not the base this delta was made from").
`modelpack --base <file or archive>` packs one
weight file against a base, given as a safetensors file or as an archive
holding one weight file that is not itself a delta. `verify` and `restore`
take the same `--base`, refuse a delta without it and refuse another base
(exit 3). `info` names each file's base. A CLI base stays unchanged and
available through the last operation that reads it; on Windows its source
file stays open with writes and deletes denied, and on Unix it is read into a
private copy. The CLI releases that mapping or buffer only after the last
use. The fill path takes an explicit section loan and a read-only mapping
until the last delta unit has been decoded. The decoded fine-tune still has
its own proof: recorded 16 MiB spans, or its whole digest on a first fill.
Restore checks the whole digest at completion against the index; as with any
pack, that alone verifies the pack's claimed bytes, and the caller compares
an independently known digest when identity matters (INF-MP1). A wrong
immutable base whose digest is supplied by a caller is rejected by the
fine-tune's trusted span or digest proof if it changes decoded output. On a
failed restore, output may be partial and the caller must discard it; the CLI
restores to a temporary file and removes it on failure.

`ModelArchive.Bases()` reports base dependencies, but no archive store or
inventory consumes it today; modelpack only builds and reads archives. The
future shared archive-store removal/retention path is the single meeting
point that must retain a base while a stored delta names it and release the
dependency when that archive is removed. A delta whose base is absent is
fetched as the whole fine-tune (VISION 2026-10-02 (3)); there is no current
store-level retention behavior to qualify. The independent caller that uses
a base section across fills keeps its own loan until done. Costs are bounded
per unit (2 MiB decoded; for exp-ans-v1 at most 16 bytes of packed overhead)
and Restore decodes in a 256 MiB window (INF-MP1, INF-MP9); there is no
contract total-object-size cap. ProveBase's one full SHA-256 pass is O(base
length), but it adds no base-sized copy and no per-unit whole-base hash.

- Forwarding citation [INF-MP13] Admission. See the [canonical requirement](https://github.com/openabstractions/abstraction-storage/blob/main/CONTRACT.md#model-pack-storage).

**[INF-MP14] The decode policy.** Rulings 2026-11-22 §2 (Decoding devices:
residency chooses the device per fill). `FillOptions.Choice`, a
`DeviceChoice`, decides for each fill of `FillZipWith` and `FillAdmitted`
whether its `FixedDevice` or the CPU decodes the file's `exp-fixed3-v1`
units. The CPU decodes by default. The device decodes while the machine is
on battery, or while programs other than this one keep at least a set share
of core time busy. The policy is data: `decodepolicy.json` holds
`DecodePolicy` values by profile name (`device_on_battery`,
`device_when_cores_busy`, `load_window_ms`, `load_reading_max_age_ms`), a
host's engine profile names one, and `default` serves every other name.
`ParseDecodePolicies` refuses data with no default or a value out of
bounds. The readings come from resource's platform binding (RES-P1)
through `SystemConditions`, and a test injects its own `Conditions`. Core
load is the share of core time other programs kept busy since a reading at
least `load_window_ms` and at most `load_reading_max_age_ms` old; with no
such reading the fill measures one window, bounded by the fill's
context. The power source is read first; on battery with
`device_on_battery` no load is measured. The CPU decodes, and nothing is
read, for a file with no unit a device takes, with no device (the
`DeviceChoice` names why) and with a device that refuses work after a
failure or distrust (INF-MP10). A device another fill holds hands this fill
to the CPU. A reading that fails counts as mains power and idle cores and is
logged; outside Windows both readings fail. Every choice is logged with
its reason and reported in `FillReport.Decision`. A device the policy chose
that fails hands its batch and every later one to the CPU, as INF-MP10
says, logged through the choice's log. Without a `Choice`, `FillOptions.Device`
keeps INF-MP10's behaviour. The GPU decoder the ruling names as a third
implementation is not built.

- Forwarding citation [INF-MP15] Pack on ingest. See the [canonical requirement](https://github.com/openabstractions/abstraction-storage/blob/main/CONTRACT.md#model-pack-storage).
- Forwarding citation [INF-MP16] Catalogue representations. See the [canonical requirement](https://github.com/openabstractions/abstraction-storage/blob/main/CONTRACT.md#model-pack-storage).
- Forwarding citation [INF-MP17] Loading from packages. See the [canonical requirement](https://github.com/openabstractions/abstraction-storage/blob/main/CONTRACT.md#model-pack-storage).
