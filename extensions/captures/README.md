# Quick capture

Save a note or link at once, without starting a conversation. Captures are kept in this extension's own records.

## What it does

- Saves from its page and from the **Save a quick note** shortcut. A save is acknowledged only after it is stored, and
  sending the same operation again returns the first capture.
- Sorts each new capture with one model call: a short title, what to do with it, and which kinds of personal information
  it carries. A call that fails is tried again on a later round, five times at most; then the capture is left for the
  owner as "Needs review". A model that is paused or not set up does not count as a try.
- Sends one quiet notification for each sorted capture. The notice is stored together with the sort result and carries a
  stable occurrence key, so a retry or a restart does not send it twice. It is given up on after five failed tries.
- Gives scheduled briefings how many captures wait, and those filed in the last 24 hours.

A capture that carries a kind of personal information, or that has not been sorted yet, is only ever counted outside the
owner's own list: notifications and briefings never contain its title, text, link or track.

## Permissions

| Permission | Why |
| --- | --- |
| `storage.records` | Keep the captures and their indexes. |
| `models` | Sort captures with the model the owner picks for this extension. The extension never sees a key. |
| `notify` | Tell the owner that a capture was sorted. |
| `routine_facts` | Add the counts and the captures that may be named to scheduled briefings. |

`models`, `notify` and `routine_facts` are new in 0.2.0. Persona asks the owner before an upgrade that adds permissions
and does not install it by itself. Each one is optional at run time: without it, saving works and that step is skipped.

## The built-in quick capture

The built-in module still receives what the apps, the watch and Siri send. This extension asks for no permission that
reads those captures and works only on the ones saved to it, so the two never handle the same capture. Installing it does
not switch the apps over.

Sorted captures are not filed anywhere yet. Where to file them is a separate decision
([#42443](https://github.com/nwverse/persona/issues/42443)), so they stay in the list.
