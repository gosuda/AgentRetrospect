# Engineering judgments — gosunuts

The [December 28 retrospective](2026-12-28.md) identified recurring requests to simplify ownership and verify fixes. The [January 2 snapshot](2027-01-02.md) raised a harder question: when does a request to remove a wrapper mean the wrapper is actually redundant?

These five judgments describe how I would make that kind of decision. The checks are ways to test each judgment on a future change, not evidence that it has already improved outcomes.

## Architecture

### 1. Remove forwarding layers, not owners of behavior

**When:** A package split or interface change leaves a helper between a caller and the component that owns the state.

**Decision:** Call the owner directly if the helper only forwards the same arguments and result. Remove unused entry points in the same change. Keep a boundary that enforces an invariant, such as releasing a resource on error. Removing that boundary can turn one cleanup obligation into several.

**Check:** Trace a successful call and a failing call. Identify where the state changes and who releases resources in each case. If callers now repeat cleanup or validation, the removed layer did more than forward a call.

### 2. Decide compatibility by who can upgrade together

**When:** A change affects an internal API, a deployed SDK, or a protocol shared with independently released peers.

**Decision:** Migrate callers that ship together in one change and delete the old internal entry point. Preserve the supported wire format for clients that cannot upgrade at the same time. A clean build of the current tree says nothing about those clients.

**Check:** Build the migrated callers and exercise the changed operation with a supported older client against the new service. Check the response as the older client sees it, including the error case.

### 3. Make added complexity earn its place

**When:** An optimization or fallback introduces another mode, cache, or recovery path.

**Decision:** Name the operational problem and the result that would justify the extra path before adding it. A cache may reduce repeated work, for example, but it also creates a new question: when is a cached answer no longer valid?

**Check:** Compare the simpler implementation and the proposed one on the same representative workload. For a cache, measure the benefit on repeated reads and check correctness after the underlying data changes. Prefer the simpler version if it already meets the requirement.

## Execution

### 4. Finish the work already authorized

**When:** An implementation request covers several steps, such as changing an interface, migrating callers, and verifying behavior.

**Decision:** Carry the change through the agreed endpoint. Stopping after the interface change leaves the developer to discover which callers still need work. Pause when a new decision or permission is needed, not merely because one step is complete. Permission to implement locally does not imply permission to publish.

**Check:** Start at the user-facing entry point and exercise the changed behavior. Report what worked and identify any requested step that remains blocked, with the specific decision or access it needs.

## Verification

### 5. Test the condition that failed

**When:** A failure occurs at runtime or during deployment, but compilation and existing tests pass.

**Decision:** Recreate the relevant condition and identify the observable failure. For example, if a restart loses a saved change, reading it back from the same process can pass even when nothing reached disk.

**Check:** In that example, save through the normal entry point, stop the process, and read the value from a fresh process. Confirm the check distinguishes the broken behavior from the fix. Keep additional tests only when they catch a different failure.
