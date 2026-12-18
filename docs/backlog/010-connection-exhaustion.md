# A local process can take every connection of the daemon

**Created**: 2026-12-18

**Status**: Open; risk accepted by the owner on 2026-12-18. No code exists yet.

## Evidence

Design review round 4 of feature 010, at `f611d82`: with a scaled copy of the planned limit (close at accept when
full), a process that opened every slot and reopened each after the header timeout made all requests on new connections
fail.

Design review round 6, at `6fbac4d`: a direct HTTP client with the token is not held to the relay's 10-connection cap
and can fill all 128 too. The owner accepted this on 2026-12-18.

## Cause

The daemon allows 128 connections (16 when the review ran) and closes a new one when all are taken, before it can know whether the caller has the
token. A `--connect` relay needs a new connection for its ping, so a quiet relay ends too.

## Fix

Drop the oldest connection that has not authenticated instead of refusing the new one. Authenticated connections are
never dropped. A retry in the relay is
not enough on its own: after a reset it cannot know whether a send was received. This does not cover a client with the
token, which would need its own limit or the dropping of idle authenticated connections.

## Review trigger

Before the next tagged release that includes `serve`, or a report of `serve` refusing connections.
