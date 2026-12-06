import type { KnowledgeWorkspace } from './KnowledgeWorkspace';

export function knowledgePriorityTone(priority:string):string { return priority==='P0' ? 'attention' : priority==='P1' ? 'working' : priority==='P2' ? 'blue' : 'secondary'; }
export function knowledgeRelevanceTone(relevance:number):string { return relevance>=70 ? 'attention' : relevance>=40 ? 'working' : 'neutral'; }
export function knowledgeInk(tone:string,_dark:boolean=false):ResourceColor {
  if (tone==='attention') return $r('app.color.persona_needs_mark');
  if (tone==='working') return $r('app.color.persona_working_mark');
  if (tone==='blue') return $r('app.color.persona_chart_blue');
  return $r('app.color.persona_knowledge_neutral');
}
export function knowledgeWash(tone:string,_dark:boolean=false):ResourceColor {
  if (tone==='attention') return $r('app.color.persona_knowledge_attention_wash');
  if (tone==='working') return $r('app.color.persona_knowledge_working_wash');
  if (tone==='blue') return $r('app.color.persona_knowledge_blue_wash');
  return $r('app.color.persona_knowledge_neutral_wash');
}

/** The phone's root navigation bar borrows actions only while their actual knowledge page is visible. */
@ObservedV2
export class KnowledgeLandingMenu {
  @Trace tags:string[]=[];
  @Trace selected:string='';
  @Trace query:string='';
  private source:KnowledgeWorkspace|undefined;
  private valid:(()=>boolean)|undefined;
  private openMap:(()=>void)|undefined;
  bind(source:KnowledgeWorkspace,current:()=>boolean,map:()=>void):void {
    this.source=source;this.valid=current;this.openMap=map;
    this.tags=source.tags.slice();this.selected=source.tag;this.query=source.query.trim();
  }
  clear(source:KnowledgeWorkspace):void {
    if (this.source!==source) return;
    this.source=undefined;this.valid=undefined;this.openMap=undefined;this.tags=[];this.selected='';this.query='';
  }
  choose(tag:string):void {
    if (this.source && this.valid?.() && this.source.query.trim()===this.query &&
      (!tag || this.tags.includes(tag) && this.source.tags.includes(tag))) this.source.setTag(tag);
  }
  map():void { if (this.source && this.valid?.()) this.openMap?.(); }
}
