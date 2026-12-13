import assert from 'node:assert/strict';
import test from 'node:test';
import {readFileSync} from 'node:fs';
import * as share from '../entry/src/main/ets/core/AgentSharing.ts';

const available = {can_share:true, snapshot_id:'s', snapshot_version:'v', complete:true,
  expires_at:'2099-01-01T00:00:00Z', messages:[{role:'user', message_id:'1', text:'Hello'}]};
const ready = {ready:true, can_edit:true, origin:'https://share.example.test', source:'settings'};
const missing = {ready:false, can_edit:true, origin:'', source:''};
const call = (rows, kind='assistant') => share.readShareOpening(kind,'desk','room 1',async (path,site) => {
  if (site) assert.equal(path,'/api/v1/sharing/site');
  const item=site ? rows[2] : path.includes('share-catalog') ? rows[1] : rows[0];
  if (item instanceof Error) throw item;
  return item;
});
const failure = (code,status=403) => Object.assign(new Error(code),{status,code});
const codes = value => value.missing.map(step=>step.code);

test('preview preserves exact owner text, Markdown punctuation and folder names', () => {
  const text='  1) render_markdown\n2) ~/dir\nfind . -not -path \u0027*/.*\u0027\n';
  const parsed=share.parseShareCatalog({...available,messages:[{message_id:'x',role:'user',text}]});
  assert.equal(parsed.messages[0].text,text);
  assert.equal(share.compactShareSnippet(text),text);
  assert.equal(share.compactShareExcerpt('**render_markdown**\n~/dir'), '**render_markdown**\n~/dir');
  assert.equal(share.sanitizeShareMarkdown('[no](javascript:alert(1))').includes('javascript:'),false);
});

test('both kinds start links, catalog and unscoped address reads together and keep separate fixes',async () => {
  for (const kind of ['agent','assistant']) {
    const waiting=Promise.withResolvers(), calls=[];
    const opened=share.readShareOpening(kind,'desk','room 1',async (path,site) => {
      calls.push([path,site]);
      await waiting.promise;
      if (site) return {...missing,can_edit:false,reason:'needs_admin'};
      throw failure('owner_enrollment_required');
    });
    assert.deepEqual(calls,[[share.shareListPath(kind,'desk','room 1'),false],
      [share.shareCatalogPath(kind,'desk','room 1'),false],['/api/v1/sharing/site',true]]);
    waiting.resolve();
    assert.deepEqual(codes(await opened),['device','site']);
  }
});

test('fresh, ready, older hub and partial failures do not discard independent results',async () => {
  const list={shares:[{share_id:'saved',status:'active'}]};
  assert.deepEqual(codes(await call([list,available,missing])),['site']);
  assert.deepEqual(codes(await call([list,available,ready])),[]);
  assert.deepEqual(codes(await call([list,available,failure('route_not_found',404)])),[]);
  assert.deepEqual(codes(await call([list,available,failure('timeout',503)])),['site_read']);
  assert.deepEqual(codes(await call([list,available,{ready:true}])),['site_read']);
  assert.deepEqual(codes(await call([failure('timeout',503),available,ready])),['links']);
  assert.deepEqual(codes(await call([list,{...available,complete:false},ready])),['incomplete']);
  assert.deepEqual(codes(await call([list,{...available,expires_at:'2000-01-01T00:00:00Z'},ready])),['stale']);
  const offline=await call([list,failure('machine_offline',503),missing]);
  assert.deepEqual(codes(offline),['offline','site']);
  assert.equal(offline.shares[0].share_id,'saved');
});

test('only a claimable Agent offers the ownership action, other blocks use plain guidance',async () => {
  const denial={can_share:false,can_claim:true,reason:'ownership_unbound'};
  assert.deepEqual(codes(await call([{shares:[]},denial,ready],'agent')),['claim']);
  assert.deepEqual(codes(await call([{shares:[]},denial,ready])),['ownership']);
  assert.deepEqual(codes(await call([{shares:[]},failure('node_outdated'),ready])),['update']);
  assert.deepEqual(codes(await call([{shares:[]},failure('manager_owner_unbound'),ready])),['ownership']);
  assert.deepEqual(codes(await call([{shares:[]},failure('public_origin_unavailable'),missing])),['site']);
  assert.deepEqual(codes(await call([{shares:[]},available,{...ready,ready:false}])),['viewer']);
});

test('both kinds carry the work choice through preview, create and guarded widening', () => {
  for (const targetKind of ['assistant','agent']) {
    const base={targetKind, includeFuture:false, showTools:true, snapshotId:'s',snapshotVersion:'v',selection:{mode:'all'}};
    const target=share.parseShareMetadata({share_id:'id',revision:3,content_version:7});
    assert.equal(share.buildSharePreviewPayload({...base,operation:'create'}).show_tools,true);
    assert.equal(share.buildShareCreatePayload({...base,expiresInDays:3,insecureTransportAck:true}).show_tools,true);
    assert.equal(share.isWideningShareEdit({...base,target,replacingSelection:false}),true);
    const patch=share.buildSharePatchPayload({...base,expectedRevision:3,expectedContentVersion:7,insecureTransportAck:true});
    assert.equal(patch.show_tools,true);
    assert.equal(patch.expected_content_version,7);
    assert.deepEqual(patch.acknowledgement,{insecure_transport:true});
  }
});

test('edit deadlines use one stable timestamp and respect the original 30 day limit', () => {
  const start='2026-11-01T00:00:00Z', now=Date.parse('2026-11-24T00:00:00Z');
  assert.equal(share.shareExpiry(start,7,now),'2026-12-01T00:00:00.000Z');
  assert.equal(share.shareExpiry(start,7,now+1),'');
  assert.equal(share.shareExpiry(start,30,now),'');
  assert.equal(share.shareExpiry('broken',3,now),'');
  assert.equal(share.shareExpiry(start,0,now),'');
});

test('only an active public share address is eligible for automatic copying', () => {
  const suffix='/share/'+'x'.repeat(64);
  for (const origin of ['https://demo.example.test','http://demo.example.test:8180']) {
    assert.equal(share.copyableShareUrl(origin+suffix,'active'),origin+suffix);
    assert.equal(share.copyableShareUrl(origin+suffix,'expired'),'');
    assert.equal(share.copyableShareUrl(origin+suffix,'revoked'),'');
  }
  for (const raw of ['file://bad'+suffix,'https://person@example.test'+suffix,'https://example.test'+suffix+'?track=1',
    'https://example.test'+suffix+'#open','https://example.test/path','https://example.test'+suffix.slice(0,-1)]) {
    assert.equal(share.copyableShareUrl(raw,'active'),'');
  }
});
