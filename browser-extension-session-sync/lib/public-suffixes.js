// Compact subset of the Public Suffix List used only to derive the registrable site (eTLD+1) of the
// active tab before requesting a per-site permission. The Hub re-validates every site, origin and
// cookie with the full Public Suffix List, so a rule missing here fails closed on the Hub instead of
// widening scope. The list holds ASCII multi-label ICANN suffixes for common country-code TLDs plus
// common private hosting suffixes, wildcard rules and exception rules, filtered to the snapshot the
// Hub's publicsuffix library ships.

export const MULTI_LABEL_SUFFIXES = new Set(
  (
    "ac.ae ac.bd ac.bw ac.ci ac.cn ac.cy ac.eg ac.fj ac.gn ac.id ac.il ac.im ac.in ac.ir ac.jp ac.ke ac.kr ac.lk " +
    "ac.ls ac.ma ac.me ac.ml ac.mu ac.mw ac.mz ac.ni ac.nz ac.pa ac.pk ac.pr ac.rw ac.sz ac.th ac.tz ac.ug ac.uk " +
    "ac.vn ac.za ac.zm ac.zw act.au ad.jp adm.br adm.ec adv.br adv.mz agr.br appspot.com arq.br art.br art.do " +
    "art.dz art.ec art.ml art.sn asn.au ato.br azurewebsites.net bio.br biz.az biz.cy biz.et biz.fj biz.gh biz.id " +
    "biz.in biz.ki biz.ls biz.mw biz.my biz.ni biz.pk biz.pl biz.pr biz.tr biz.vn biz.zm blog.bo blog.br " +
    "blogspot.com cloudfront.net cng.br cnt.br co.ae co.am co.ao co.az co.bd co.bi co.bj co.bw co.ci co.cm co.gg " +
    "co.id co.il co.im co.in co.io co.ir co.je co.jp co.ke co.kr co.ls co.ma co.me co.mg co.mu co.mw co.mz co.na " +
    "co.ni co.nz co.om co.rw co.st co.sz co.th co.tz co.ug co.uk co.ve co.za co.zm co.zw com.al com.am com.ar " +
    "com.au com.az com.ba com.bd com.bh com.bi com.bj com.bo com.br com.by com.ci com.cm com.cn com.co com.cu " +
    "com.cv com.cy com.do com.dz com.ec com.eg com.es com.et com.fj com.fr com.ge com.gh com.gn com.gr com.gt " +
    "com.hk com.hn com.hr com.im com.in com.io com.iq com.jo com.kh com.ki com.km com.kw com.kz com.lb com.lk " +
    "com.lr com.ly com.mg com.mk com.ml com.mo com.mt com.mu com.mw com.mx com.my com.na com.ng com.ni com.om " +
    "com.pa com.pe com.ph com.pk com.pl com.pr com.pt com.py com.qa com.re com.sa com.sb com.sc com.sg com.sl " +
    "com.sn com.so com.st com.sv com.tn com.to com.tr com.tw com.ua com.ug com.uy com.ve com.vn com.vu com.ws " +
    "com.zm coop.ar coop.br coop.in coop.km coop.mw coop.py coop.rw cri.br cri.nz def.br deno.dev dr.in dr.tr " +
    "ed.ao ed.ci ed.jp edu.al edu.ao edu.ar edu.au edu.az edu.ba edu.bd edu.bh edu.bi edu.bj edu.bo edu.br edu.ci " +
    "edu.cn edu.co edu.cu edu.cv edu.do edu.dz edu.ec edu.eg edu.es edu.et edu.fj edu.ge edu.gh edu.gn edu.gr " +
    "edu.gt edu.hk edu.hn edu.in edu.io edu.iq edu.jo edu.kh edu.ki edu.km edu.kw edu.kz edu.lb edu.lk edu.lr " +
    "edu.ls edu.ly edu.me edu.mg edu.mk edu.ml edu.mo edu.mt edu.mw edu.mx edu.my edu.mz edu.ng edu.ni edu.om " +
    "edu.pa edu.pe edu.ph edu.pk edu.pl edu.pr edu.pt edu.py edu.qa edu.sa edu.sb edu.sc edu.sg edu.sl edu.sn " +
    "edu.so edu.st edu.sv edu.to edu.tr edu.tw edu.ua edu.ug edu.uy edu.ve edu.vn edu.vu edu.ws edu.za edu.zm " +
    "eng.br eng.ec eng.jo es.kr esp.br firebaseapp.com firm.in firm.ve fly.dev fnd.br fot.br fot.ec fst.br gen.in " +
    "gen.nz gen.tr github.io gitlab.io go.ci go.id go.jp go.ke go.kr go.th go.tz go.ug gob.ar gob.bo gob.cu " +
    "gob.do gob.ec gob.es gob.gt gob.hn gob.mx gob.ni gob.pa gob.pe gob.pk gob.sv gob.ve gov.ae gov.al gov.ao " +
    "gov.ar gov.au gov.az gov.ba gov.bd gov.bf gov.bh gov.br gov.bw gov.by gov.cd gov.cm gov.cn gov.co gov.cy " +
    "gov.do gov.dz gov.ec gov.eg gov.et gov.fj gov.ge gov.gh gov.gn gov.gr gov.hk gov.il gov.in gov.io gov.iq " +
    "gov.ir gov.jo gov.kh gov.ki gov.km gov.kw gov.kz gov.lb gov.lk gov.lr gov.ls gov.ly gov.ma gov.me gov.mg " +
    "gov.mk gov.ml gov.mo gov.mr gov.mu gov.mw gov.my gov.mz gov.na gov.ng gov.om gov.ph gov.pk gov.pl gov.pr " +
    "gov.pt gov.py gov.qa gov.rw gov.sa gov.sb gov.sc gov.sg gov.sl gov.so gov.tn gov.to gov.tr gov.tw gov.ua " +
    "gov.ug gov.uk gov.ve gov.vn gov.ws gov.za gov.zm gov.zw govt.nz gr.jp grp.lk gv.ao herokuapp.com hs.kr id.au " +
    "id.bd id.cv id.fj id.ir id.ly id.vn idv.hk idv.tw imb.br in.ni in.th in.ua ind.br ind.gt ind.in ind.kw " +
    "ind.tn inf.br inf.cu inf.mk info.az info.bd info.bj info.bo info.ec info.eg info.et info.fj info.in info.ke " +
    "info.ki info.ls info.ml info.ni info.pl info.pr info.tn info.tr info.tz info.ve info.vn info.zm int.ar " +
    "int.az int.bo int.ci int.cv int.in int.lk int.mw int.ni int.pt int.ve int.vn it.ao it.bd it.kr kg.kr lg.jp " +
    "lg.ua ltd.cy ltd.lk ltd.uk me.eg me.in me.ke me.kr me.so me.tz me.uk med.br med.ec med.ly med.om med.pa " +
    "med.sa mil.ae mil.al mil.ar mil.az mil.ba mil.bd mil.bo mil.br mil.by mil.cn mil.co mil.cy mil.do mil.ec " +
    "mil.eg mil.fj mil.gh mil.gt mil.hn mil.id mil.in mil.io mil.iq mil.jo mil.km mil.kr mil.kz mil.mg mil.my " +
    "mil.mz mil.ng mil.ni mil.nz mil.pe mil.ph mil.pl mil.py mil.qa mil.rw mil.st mil.to mil.tr mil.tw mil.tz " +
    "mil.ug mil.uy mil.ve mil.za mil.zm mil.zw mobi.ke mobi.ng mobi.tz ms.kr muni.il mus.br name.az name.eg " +
    "name.et name.fj name.hr name.mk name.my name.ng name.pr name.qa name.tr name.vn ne.jp ne.ke ne.kr ne.tz " +
    "ne.ug net.ae net.al net.am net.ar net.au net.az net.ba net.bd net.bh net.bj net.bo net.br net.bw net.ci " +
    "net.cm net.cn net.co net.cu net.cv net.cy net.do net.dz net.ec net.eg net.et net.fj net.ge net.gg net.gh " +
    "net.gn net.gr net.gt net.hk net.hn net.id net.il net.im net.in net.io net.iq net.ir net.je net.jo net.kh " +
    "net.ki net.kw net.kz net.lb net.lk net.lr net.ls net.ly net.ma net.me net.mk net.ml net.mo net.mt net.mu " +
    "net.mw net.mx net.my net.mz net.na net.ng net.ni net.nz net.om net.pa net.pe net.ph net.pk net.pl net.pr " +
    "net.pt net.py net.qa net.rw net.sa net.sb net.sc net.sg net.sl net.so net.st net.th net.tn net.to net.tr " +
    "net.tw net.ua net.uk net.uy net.ve net.vn net.vu net.ws net.za net.zm netlify.app ngo.lk ngo.ph ngo.za " +
    "ngrok.io nic.in nic.za nis.za nom.co nom.es nom.fr nom.io nom.km nom.mg nom.ni nom.pa nom.pe nom.pl nom.ve " +
    "nom.za not.br nsw.au nt.au odo.br og.ao ong.br onrender.com or.bi or.ci or.id or.jp or.ke or.kr or.mu or.th " +
    "or.tz or.ug org.ae org.al org.am org.ao org.ar org.au org.az org.ba org.bd org.bh org.bi org.bj org.bo " +
    "org.br org.bw org.ci org.cn org.co org.cu org.cv org.cy org.do org.dz org.ec org.eg org.es org.et org.fj " +
    "org.ge org.gg org.gh org.gn org.gr org.gt org.hk org.hn org.il org.im org.in org.io org.iq org.ir org.je " +
    "org.jo org.kh org.ki org.km org.kw org.kz org.lb org.lk org.lr org.ls org.ly org.ma org.me org.mg org.mk " +
    "org.ml org.mo org.mt org.mu org.mw org.mx org.my org.mz org.na org.ng org.ni org.nz org.om org.pa org.pe " +
    "org.ph org.pk org.pl org.pr org.pt org.py org.qa org.rw org.sa org.sb org.sc org.sg org.sl org.sn org.so " +
    "org.st org.sv org.sz org.tn org.to org.tr org.tw org.ua org.ug org.uk org.uy org.ve org.vn org.vu org.ws " +
    "org.za org.zm org.zw pages.dev pb.ao pe.kr plc.ly plc.uk pp.az pro.az pro.br pro.cy pro.ec pro.fj pro.in " +
    "pro.om pro.pr pro.vn pvt.ge qld.au qsl.br re.kr rec.br rec.ve repl.co res.in s3.amazonaws.com sa.au sc.cn " +
    "sc.ke sc.kr sc.ls sc.tz sc.ug sch.ae sch.bd sch.id sch.ir sch.jo sch.lk sch.ly sch.ng sch.qa sch.sa sch.zm " +
    "school.ge school.nz school.za soc.dz soc.lk srv.br supabase.co tas.au tel.tr tmp.br trycloudflare.com tur.ar " +
    "tur.br tur.ec vercel.app vet.br vet.ec vic.au wa.au waw.pl web.app web.bo web.do web.id web.lk web.ni web.pk " +
    "web.tr web.ve web.za workers.dev"
  ).split(" ").filter(Boolean),
);

// A wildcard rule *.parent makes every single label directly under parent a public suffix.
export const WILDCARD_SUFFIXES = new Set(["ck", "er", "fk", "jm", "mm", "np", "pg", "nom.br", "kawasaki.jp", "kitakyushu.jp", "kobe.jp", "nagoya.jp", "sapporo.jp", "sendai.jp", "yokohama.jp"]);

// An exception rule !name means the public suffix of name is its parent, not name itself.
export const EXCEPTION_SUFFIXES = new Set(["www.ck", "city.kawasaki.jp", "city.kitakyushu.jp", "city.kobe.jp", "city.nagoya.jp", "city.sapporo.jp", "city.sendai.jp", "city.yokohama.jp"]);
