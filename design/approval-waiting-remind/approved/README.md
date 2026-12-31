# Approval waiting and Remind

Cheese approved Doop snapshot `UGq7ARuYjj` on 31 December 2026.

RC-333 records the Gate 2 approval, exact UX review and implementation handoff.

Doop reported 78 unchanged frames and zero additions, removals or changes before and after export. The manifest records 23 selected frames, their native sizes and checksums. The HTML retains Doop component references and prototype actions. Use Doop for prototype playback. The repository exports use their CSS fallback fonts. The UX reviewer recorded 60 of 60 exported replay steps passed and zero scoped prototype problems across 126 interactions. Signed-in player replay was pending.

## Build requirements

- Pending shared issue requests show the workspace owner's name and role and offer **Remind**. Deliver at most one owner Inbox notice per request in a rolling 24-hour window, including concurrent attempts and retries. Link the notice to the shared issue. Omit proposed values from non-owner views and notices.
- In private chat, keep the waiting view for agent profile requests. For repository requests, show **Ask in a shared issue** and the owner's name and role. Only shared issues offer **Remind**.
- Show sending, failed with retry, and already-reminded states. Keep mobile approve and decline receipts on the issue reached from Inbox. Follow these requirements where the prototype simulates delivery or routes the receipt through chat.
- Verify the reminder limit, access and receipt paths at 1440 px and 390 px before implementation handoff.
- Deliver the [agent profile card](https://github.com/cheese-work/re-multica/pull/638), then the add-repository card, then waiting and Remind on the merged card work. E5 activation requires separate approval.

## Screen notes

- [Waiting and Remind](screens/non-owner-configuration-card.md)
- [Routing a repository request from private chat](screens/shared-issue-routing.md)
