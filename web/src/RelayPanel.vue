<script setup>
import {computed, onBeforeUnmount, onMounted, ref} from 'vue'
import {ArrowLeft,ArrowDown,ArrowRight,Check,CheckCircle2,CircleAlert,Clipboard,Copy,Database,Fingerprint,Globe,LoaderCircle,Plus,RefreshCw,RotateCcw,Server,ShieldCheck,Trash2,WifiOff} from 'lucide-vue-next'
import Panel from './Panel.vue'
import {api} from './api'
import {bytes} from './model'

const props=defineProps({system:Boolean})
const emit=defineEmits(['close','lock','refresh'])
const screen=ref('home'), busy=ref(false), error=ref(''), message=ref('')
const server=ref(null), progress=ref(null), probe=ref(null)
const form=ref({name:'',server:'',private:''}), saved=ref(false), returning=ref(false)
const password=ref(''), code=ref(''), ticket=ref(''), preview=ref(null), confirm=ref(false), remove=ref(null)
const info=computed(()=>server.value?.info), live=computed(()=>server.value?.live)
const alias=computed(()=>probe.value?.relay?.key===live.value?.relay?.key)
const initial=computed(()=>probe.value?.kind==='empty')
const running=computed(()=>!!progress.value?.running)
const current=computed(()=>server.value?.address||{})
const destination=computed(()=>probe.value?.relay||{})
const freshAddress=computed(()=>current.value.server!==destination.value.server||(current.value.private||'')!==(destination.value.private||''))
const canMove=computed(()=>!!info.value&&!info.value.forward&&!info.value.frozen&&!running.value)
const allowed=computed(()=>canMove.value&&freshAddress.value&&(alias.value?probe.value?.kind==='active':initial.value?probe.value?.setupAvailable:probe.value?.kind==='retired'&&destination.value.key===server.value.previous?.key))
const percent=computed(()=>progress.value?.total?Math.floor(progress.value.bytes*100/progress.value.total):progress.value?.phase==='done'?100:0)
const stageNames={checking:'核对两端身份',freezing:'暂停原中心写入',claiming:'确认目标容量',copying:'复制清单和密文',verifying:'核验密文和签收回执',switching:'通知设备切换',done:'已切换中转服务器',failed:'迁移未完成'}
const kindNames={active:'正在使用',retired:'已停止写入',empty:'空白服务器',receiving:'正在接收迁移',frozen:'已暂停写入'}
const headline=computed(()=>({home:'中转服务器',new:'添加服务器',check:'连接检测',confirm:alias.value?'更新中转地址':returning.value?'迁回原服务器':'迁移中转服务器',moving:'迁移进度',import:'导入迁移凭证',cancel:'恢复原中心写入',clear:'补发撤销回执',remove:'移除候选服务器',ticket:'迁移凭证'})[screen.value])
const targetWarning=computed(()=>{
 if(!probe.value)return ''
 if(!freshAddress.value)return '这就是当前地址，无需切换。'
 if(!canMove.value)return '请先恢复当前中心连接，或完成正在进行的迁移。'
 if(alias.value)return '两组地址对应同一个中心。只更新连接地址，无需复制数据。'
 if(initial.value)return probe.value.setupAvailable?'可迁入。需要在新服务器读取 20 位初始化码。':'初始化码已过期。请在新服务器运行 hub-invite 重新签发，再次检测。'
 if(probe.value.kind==='retired')return allowed.value?'将复制当前中心的最新数据，原中心的旧副本会被替换。':'这不是最近一次迁出的中心，无法直接写入。'
 if(probe.value.kind==='receiving')return '目标有未结束的迁移。如果原中心已取消该批次，补发撤销回执可以清理临时数据。'
 return '该服务器已有数据。为保护原有设备和文件，无法覆盖。'
})
const lifetime=new AbortController()
let timer
function erase(){
 password.value='';code.value='';ticket.value='';preview.value=null;confirm.value=false
}
function show(id){
 screen.value=id;error.value='';message.value='';erase()
}
function close(){if(!busy.value)emit('close')}
async function run(fn){
 if(busy.value)return
 busy.value=true;error.value='';message.value=''
 try{await fn()}catch(e){if(!lifetime.signal.aborted){if(e.status===423)emit('lock');else error.value=e.message}}
 finally{busy.value=false;password.value=''}
}
const request=(path='',body)=>api('relay'+path,'',body,lifetime.signal)
async function load(){
 const res=await request()
 if(lifetime.signal.aborted)return
 server.value=res.server;progress.value=res.progress
 if(running.value){show('moving');poll()}
}
function home(){show('home');run(load)}
function create(){form.value={name:'',server:'',private:''};probe.value=null;saved.value=false;returning.value=false;show('new')}
function test(item=null,back=false){
 const address=item?.relay||form.value
 run(async()=>{
   const checked=await request('/check',{server:address.server,private:address.private})
   if(item&&item.relay.key!==checked.relay.key)throw new Error('服务器身份与保存时不同，已停止切换。请在服务器本机核实指纹。')
   returning.value=back;saved.value=!!item;probe.value=checked
   if(item)form.value={name:item.name,server:address.server,private:address.private||''}
   show('check')
 })
}
function add(){
 run(async()=>{
   await request('/add',{name:form.value.name,relay:destination.value})
   saved.value=true;message.value='已加到本机候选列表。'
 })
}
function eraseSaved(){
 run(async()=>{await request('/remove',{relay:remove.value.relay});show('home');await load();message.value='已从本机候选列表移除。'})
}
function authorize(){
 if(!confirm.value||busy.value)return
 run(async()=>{
   let path,params
   if(screen.value==='confirm'){path='/start';params={relay:destination.value,code:code.value}}
   else if(screen.value==='import'){path='/apply';params={ticket:ticket.value}}
   else if(screen.value==='clear'){path='/clear';params={id:probe.value.pending,relay:destination.value}}
   else{path='/cancel';params={id:info.value?.frozen?.id}}
   const pending=request(path,{...params,pass:password.value,confirm:true})
   password.value='';code.value=''
   await pending
   if(path==='/start'){
     show('moving');progress.value={phase:'checking',running:true,destination:destination.value.server};poll()
   }else{
     show('home');await load();message.value=path==='/clear'?'已清理目标的临时数据，重新检测后可以再次迁移。':path==='/apply'?'已验证并更新本机中转地址。':'原服务器已恢复写入。';emit('refresh')
   }
 })
}
function poll(){
 clearTimeout(timer)
 if(lifetime.signal.aborted)return
 timer=setTimeout(async()=>{
  try{
   progress.value=await request('/progress')
   if(!progress.value.running){emit('refresh');return}
  }catch(e){if(e.status===423){emit('lock');return}error.value=e.message}
  poll()
 },650)
}
function stop(){run(async()=>{await request('/stop',{});message.value='正在恢复原服务器…'})}
function readTicket(){
 run(async()=>{preview.value=await request('/preview',{ticket:ticket.value});confirm.value=false})
}
async function copy(){
 try{await navigator.clipboard.writeText(server.value.ticket);message.value='已复制。请通过可信渠道交给离线设备。'}
 catch{error.value='请选中上方凭证后手动复制。'}
}
const stamp=ms=>new Date(ms).toLocaleDateString('zh-CN')
onMounted(async()=>{await run(load)})
onBeforeUnmount(()=>{lifetime.abort();clearTimeout(timer);erase()})
</script>
<template>
 <Panel class="relay-dialog" :title="headline" :locked="busy" @close="close">
 <section class="relay-body">
  <div v-if="!server" class="relay-loading"><LoaderCircle v-if="busy" :size="23" class="spin"/>{{busy?'正在检测当前中转服务器…':''}}</div>
  <template v-else-if="screen==='home'">
    <div class="current-relay">
      <div class="relay-row">
       <span class="relay-symbol"><Server :size="21"/></span>
       <div class="clip"><b>{{server.endpoint||current.server}}</b>
        <p v-if="live&&info"><span class="relay-online">{{info.forward?'已转移':info.frozen?'暂停写入':'已连接'}}</span> · {{live.latency}} ms · v{{live.version}} · {{live.certificateUntil?'TLS 1.3':'本机回环'}}</p>
        <p v-else>当前服务器</p>
       </div>
       <button class="icon-btn" aria-label="刷新中转信息" @click="home" :disabled="busy"><RefreshCw :class="{spin:busy}" :size="16"/></button>
      </div>
      <div v-if="info" class="relay-numbers">
        <div><span>暂存用量</span><b>{{bytes(info.used)}} / {{bytes(info.quota)}}</b></div>
        <div><span>磁盘可用</span><b>{{info.free<0?'未知':bytes(Math.max(0,info.free-info.reserve))}}</b></div>
        <div><span>待收任务</span><b>{{info.active}} 个</b></div>
      </div>
      <details v-if="live" class="relay-technical">
       <summary>地址与身份</summary>
       <p>服务地址　{{current.server}}</p>
       <p v-if="current.private">私网优先　{{current.private}}</p>
       <p>服务指纹　<code>{{live.fingerprint}}</code></p>
       <p v-if="live.certificateUntil">证书有效至 {{stamp(live.certificateUntil)}}</p>
      </details>
    </div>
    <p v-if="server.error" class="relay-alert"><WifiOff :size="17"/>{{server.error}}</p>
    <div v-if="info?.forward" class="relay-alert"><CircleAlert :size="18"/><div>原中心已停止写入。新地址为 {{info.forward.move.to.server}}，网络恢复后将自动重试。<button @click="emit('refresh');home()" class="text-btn">重新连接</button></div></div>
    <div v-if="info?.frozen&&server.owner" class="relay-alert"><CircleAlert :size="18"/><div>有一项迁移正在暂停写入。若设备意外退出，可以取消迁移，或等待 15 分钟无活动后自动恢复。<button class="text-btn" @click="show('cancel')">恢复原中心写入</button></div></div>
    <div v-if="info?.revision>0&&!info.forward" class="relay-stat">
      <span><ShieldCheck :size="16"/>第 {{info.revision}} 次切换</span>
      <span>{{info.updated}} / {{info.devices}} 台设备已确认新地址</span>
      <details class="relay-await" v-if="info.awaiting?.length"><summary>待确认的设备</summary><span>{{info.awaiting.join('、')}}</span></details>
    </div>
    <template v-if="server.owner">
      <div class="relay-heading"><h3>候选服务器</h3>
       <button class="text-btn" @click="create" :disabled="busy"><Plus :size="16"/>添加服务器</button>
      </div>
      <div v-for="item in server.candidates" :key="item.relay.server" class="relay-row relay-candidate">
        <Globe :size="18"/>
        <div class="clip"><b>{{item.name}}</b><p>{{item.relay.server}}</p></div>
        <button class="btn minor" :disabled="busy" @click="test(item)">检测</button>
        <button class="icon-btn" title="从候选列表移除" aria-label="从候选列表移除" @click="remove=item;show('remove')"><Trash2 :size="15"/></button>
      </div>
      <div v-if="!server.candidates.length" class="relay-empty">
       <Database :size="20"/><p>可以添加新的域名、VPS 或 NAS。先检测身份，再决定是否切换。</p>
      </div>
      <div class="relay-info">
       <ShieldCheck :size="16"/>
       <span>服务器间只迁移设备记录、任务和密文。文件私钥始终留在各自设备上。</span>
      </div>
      <div class="relay-row relay-previous" v-if="server.previous&&!info?.forward">
        <RotateCcw :size="17"/><div class="clip"><b>上一个中转地址</b><p>{{server.previous.server}}</p></div>
        <button class="text-btn" @click="test({name:'上一个中心',relay:server.previous},true)" :disabled="busy||!canMove">检测并迁回</button>
      </div>
    </template>
    <p v-else class="subline">只有管理员可以更换服务器。管理员切换后，本机会在下次连接时自动更新地址。</p>
    <button v-if="progress?.phase==='failed'" class="relay-alert relay-failed" @click="show('moving')"><CircleAlert :size="16"/>上次迁移未完成，查看详情 <ArrowRight :size="14"/></button>
    <div class="relay-links">
     <button class="text-btn" v-if="server.ticket" @click="show('ticket')"><Copy :size="15"/>查看迁移凭证</button>
     <button class="text-btn subtle" @click="show('import')"><Clipboard :size="15"/>导入迁移凭证</button>
    </div>
  </template>
  <form v-else-if="screen==='new'" class="relay-form" @submit.prevent="test()">
   <p class="subline">填写已部署 SendDock 0.3.0 或更新版本的服务地址。检测不会发送设备凭据。</p>
   <label>名称<input v-model.trim="form.name" placeholder="如「家用 NAS」" maxlength="64" required autocomplete="off"></label>
   <label>服务地址<input v-model.trim="form.server" type="url" placeholder="https://send.example.com/senddock" maxlength="512" required autocomplete="off" spellcheck="false"></label>
   <label>私网优先地址（可选）<input v-model.trim="form.private" type="url" maxlength="512" placeholder="可通过 Tailscale 访问的同一 HTTPS 服务" autocomplete="off" spellcheck="false"></label>
   <div class="panel-actions split"><button type="button" class="text-btn subtle" @click="home" :disabled="busy"><ArrowLeft :size="15"/>返回</button>
    <button class="btn primary" :disabled="busy"><LoaderCircle v-if="busy" :size="15" class="spin"/><Globe v-else :size="16"/>{{busy?'正在检测…':'测试连接'}}</button>
   </div>
  </form>
  <template v-else-if="screen==='check'">
   <div class="current-relay">
    <div class="relay-row"><span class="relay-symbol success"><CheckCircle2 :size="21"/></span>
     <div class="clip"><b>连接成功 · {{form.name}}</b><p>{{destination.server}}</p></div>
    </div>
    <div class="relay-pairs">
     <span>当前状态</span><b>{{kindNames[probe.kind]||'未知'}} · v{{probe.version}}</b>
     <span>连接延迟</span><b>{{probe.latency}} ms{{probe.privateLatency?' · 私网 '+probe.privateLatency+' ms':''}}</b>
     <span>传输保护</span><b>{{probe.certificateUntil?'TLS 1.3 · 证书有效至 '+stamp(probe.certificateUntil):'本机回环测试'}}</b>
     <span>服务指纹</span><code>{{probe.fingerprint}}</code>
     <template v-if="destination.private"><span>私网入口</span><b>{{destination.private}}</b></template>
    </div>
   </div>
   <div :class="allowed?'relay-info':'relay-alert'"><ShieldCheck v-if="allowed" :size="17"/><CircleAlert v-else :size="17"/><span>{{targetWarning}}</span></div>
   <p class="subline">请与目标服务器本机的指纹核对。首次部署可运行 <code>senddock hub-info --data 数据目录</code> 查看。</p>
   <div class="panel-actions">
    <button class="text-btn subtle push" @click="home" :disabled="busy"><ArrowLeft :size="15"/>返回</button>
    <button v-if="!saved" class="btn" :disabled="busy" @click="add">保存到候选列表</button>
    <button v-if="probe.kind==='receiving'&&canMove" :disabled="busy" class="btn" @click="show('clear')">补发撤销回执</button>
    <button v-if="allowed" :disabled="busy" class="btn primary" @click="show('confirm')">{{alias?'更新地址':returning?'准备迁回':'准备迁移'}}<ArrowRight :size="15"/></button>
   </div>
  </template>
  <form v-else-if="['confirm','import','cancel','clear'].includes(screen)" class="relay-form" @submit.prevent="screen==='import'&&!preview?readTicket():authorize()">
   <template v-if="screen==='import'&&!preview">
    <p class="subline">旧地址无法访问时，粘贴管理员设备上的签名迁移凭证。本机会先核对签名与版本。</p>
    <label>迁移凭证<textarea v-model.trim="ticket" required maxlength="12000" rows="5" spellcheck="false" placeholder="SD1-…"/></label>
   </template>
   <template v-else>
    <div class="route-preview">
     <div><span>当前</span><b>{{current.server}}</b></div>
     <ArrowDown v-if="screen!=='cancel'" :size="16"/>
     <div v-if="screen!=='cancel'"><span>目标</span><b>{{preview?preview.to.server:destination.server}}</b></div>
     <div v-if="preview?.to.private||destination.private&&screen==='confirm'"><span>私网</span><b>{{preview?preview.to.private:destination.private}}</b></div>
    </div>
    <template v-if="screen==='confirm'">
     <p v-if="alias" class="subline">使用同一个中心的其他地址。服务端数据不移动，已配对的设备会按签名更新地址。</p>
     <p v-else class="subline">将暂停写入，复制 {{info.jobs}} 条记录和待收密文，再校验并切换。原有下载码、配对码需重新生成。{{returning?'当前最新数据将替换旧中心的副本。':''}}请保持本机联网和解锁。</p>
     <div class="relay-info"><Fingerprint :size="17"/><span>目标指纹　<code>{{probe.fingerprint}}</code></span></div>
     <label v-if="initial">新服务器的初始化码<input type="password" v-model.trim="code" required minlength="20" maxlength="32" autocomplete="off" placeholder="新中心的 20 位初始化码"><small>在新服务器的数据目录读取 pair-code。请勿填写 SSH 密码或配对码。</small></label>
    </template>
    <p v-else-if="screen==='clear'" class="subline">将核对原中心的撤销记录。只有此前已经取消的批次才能清理，正在进行的迁移不会被中止。</p>
    <p v-else-if="screen==='cancel'" class="subline">取消尚未切换的迁移，恢复原中心写入。其他设备会继续使用原地址。</p>
    <p v-else class="subline">管理员签名已验证。地址版本 {{preview.revision}}，仅更新本机，不会重新配对。</p>
    <label class="relay-consent"><input type="checkbox" v-model="confirm" required><span>{{screen==='clear'?'我已确认要清理目标上已取消的迁移':screen==='cancel'?'确认取消这次迁移':screen==='confirm'?'已核对目标地址和指纹，同意为全部设备切换':'我已核对管理员提供的目标地址'}}</span></label>
    <label v-if="!system">本机口令<input v-model="password" type="password" required autocomplete="off"></label>
   </template>
   <div class="panel-actions split">
    <button type="button" class="text-btn subtle" :disabled="busy" @click="screen==='confirm'?show('check'):home()"><ArrowLeft :size="15"/>返回</button>
    <button class="btn primary" :disabled="busy||(!(screen==='import'&&!preview)&&!confirm)">
     <LoaderCircle v-if="busy" :size="16" class="spin"/><Fingerprint v-else :size="17"/>
     {{screen==='import'?!preview?'先验证凭证':'验证并更新本机':screen==='cancel'?'验证并恢复写入':screen==='clear'?'验证并补发':alias?'验证并更新地址':returning?'验证并迁回':'验证并迁移'}}
    </button>
   </div>
  </form>
  <template v-else-if="screen==='moving'&&progress">
   <div class="current-relay"><div class="relay-row">
    <span class="relay-symbol"><LoaderCircle v-if="running" class="spin" :size="20"/><Check v-else-if="progress.phase==='done'" :size="20"/><CircleAlert v-else :size="20"/></span>
    <div class="clip"><b>{{stageNames[progress.phase]||'正在准备迁移'}}</b><p>{{progress.destination}}</p></div>
   </div>
   <div v-if="progress.total" class="relay-progress">
    <span class="track"><span :style="{width:percent+'%'}"/></span>
    <div class="relay-stat"><span>{{bytes(progress.bytes)}} / {{bytes(progress.total)}} · {{progress.jobs}} 条记录</span><b>{{percent}}%</b></div>
   </div></div>
   <p v-if="progress.error" class="errline" role="alert">{{progress.error}}</p>
   <p class="subline" v-else-if="running">可以关闭此面板。请保持本机联网并解锁，切换前锁定客户端会中止复制。</p>
   <p v-else class="subline">本机已更新。保留旧入口，直到其他设备都连接新地址。离线设备也可导入签名迁移凭证。</p>
   <div class="panel-actions"><button class="text-btn danger" v-if="running&&progress.phase!=='switching'" :disabled="busy" @click="stop">取消迁移</button>
   <button v-if="running" class="btn" @click="close">后台继续</button><button v-else class="btn primary" @click="home">查看中转服务器</button></div>
  </template>
  <template v-else-if="screen==='ticket'">
   <p class="subline">旧地址下线前，建议保存此凭证。它含新旧地址、公开身份和签名，不含登录令牌。请只交给自己的已配对设备。</p>
   <textarea :value="server.ticket" readonly rows="5" spellcheck="false" aria-label="签名迁移凭证" @focus="$event.target.select()"/>
   <div class="panel-actions split"><button class="text-btn subtle" @click="home"><ArrowLeft :size="15"/>返回</button><button class="btn primary" @click="copy"><Copy :size="15"/>复制迁移凭证</button></div>
  </template>
  <template v-else-if="screen==='remove'">
    <b class="wrap">{{remove.name}}</b><p class="subline">仅从本机候选列表移除该地址。服务器上的数据和当前中转不受影响。</p>
    <div class="panel-actions"><button class="btn" @click="home">取消</button><button class="btn negative" @click="eraseSaved" :disabled="busy">移除</button></div>
  </template>
  <p v-if="error" class="errline" role="alert">{{error}}</p>
  <p v-if="message" class="relay-ok" role="status"><CheckCircle2 :size="16"/>{{message}}</p>
 </section>
 </Panel>
</template>
<style scoped>
.relay-dialog{width:min(560px,calc(100% - 32px))}
.relay-body,.relay-form{display:grid;grid-template-columns:minmax(0,1fr);gap:16px;font-size:13px;overflow-wrap:anywhere}
.relay-row,.relay-alert,.relay-info,.relay-stat,.relay-links,.relay-heading,.relay-ok,.relay-empty,.relay-loading,.relay-stat span{display:flex;align-items:center;gap:10px}
.relay-loading,.relay-empty{justify-content:center;min-height:76px;color:var(--muted)}
.relay-row .clip{flex:1}
.relay-row b{font-size:14px}
.relay-row p,.relay-technical,.relay-numbers span,.route-preview span,.relay-pairs span,.relay-stat,.relay-empty{font-size:12px;color:var(--muted)}
.relay-row p{margin-top:2px}
.relay-row button,.relay-links button{flex-shrink:0}
.relay-symbol{border-radius:11px;background:#e5edff;color:var(--blue);width:40px;height:40px;flex-shrink:0;display:grid;place-items:center}
.relay-symbol.success{color:var(--green);background:#dcf6ed}
.relay-online,.relay-ok{color:var(--green)}
.current-relay,.route-preview{border:1px solid #dfe7fa;background:linear-gradient(110deg,#f4f7ff,#f9fbff);border-radius:13px;padding:16px}
.relay-numbers,.relay-pairs,.relay-technical{border-top:1px solid #dfe7fa;padding-top:13px;margin-top:14px}
.relay-numbers{display:grid;grid-template-columns:1.35fr 1fr .75fr;gap:8px}
.relay-numbers b{display:block;margin-top:3px}
.relay-technical summary{cursor:pointer;color:#445771;font-weight:500}
.relay-technical p{margin-top:7px}
code,textarea{font:12px/1.65 ui-monospace,monospace;color:#354463;white-space:pre-wrap;user-select:all}
.relay-pairs{display:grid;grid-template-columns:max-content minmax(0,1fr);align-items:baseline;gap:9px 18px}
.relay-pairs b{font-weight:500}
.relay-heading,.relay-stat,.relay-links{justify-content:space-between;flex-wrap:wrap}
.relay-heading h3{font-size:14px}
.relay-empty{border:1px dashed #d8dfeb;border-radius:10px;padding:14px 20px;line-height:1.7}
.relay-info,.relay-alert{font-size:12px;line-height:1.65;align-items:flex-start;text-align:left;color:var(--muted);gap:7px}
.relay-info svg,.relay-alert svg{margin-top:1px}
.relay-info svg{color:#4a6fdc}
.relay-alert{border-radius:9px;color:#8d530e;padding:11px 13px;background:#fff6e3}
.relay-alert .text-btn{font-size:12px;display:block}
.relay-failed{align-items:center}
.relay-await{flex-basis:100%;cursor:pointer}
.relay-await span{margin-top:5px}
.relay-stat span{gap:5px;color:#496180}
.relay-stat svg,.relay-candidate>svg,.relay-previous>svg{color:var(--blue)}
.relay-candidate,.relay-previous{gap:9px}
.relay-candidate+.relay-candidate,.relay-previous,.relay-links{border-top:1px solid var(--line);padding-top:14px}
.relay-previous b,.relay-candidate b,.relay-links button{font-size:13px}
.relay-progress{margin-top:18px}
.relay-progress .track{margin-bottom:10px}
.relay-body .panel-actions{margin-top:5px}
.push{margin-right:auto}
.relay-form label{display:grid;gap:6px;font-weight:550}
.relay-form small{color:var(--muted);font-size:12px;font-weight:400}
.relay-form input:not([type=checkbox]),.relay-body textarea{width:100%;min-width:0;border:1px solid #d9e0ed;border-radius:9px;padding:10px 12px;font-weight:400;background:#fff}
.relay-body textarea{resize:vertical;user-select:text}
.relay-form label.relay-consent{display:flex;gap:8px;align-items:flex-start;cursor:pointer}
.relay-consent input{margin:3px 0;accent-color:var(--blue)}
.route-preview>div{display:grid;grid-template-columns:2.5em minmax(0,1fr);gap:6px}
.route-preview>div+div{margin-top:8px}
.route-preview svg{margin:6px;color:var(--blue)}
@media(max-width:460px){
 .current-relay,.route-preview{padding:12px}
 .relay-numbers{grid-template-columns:1fr 1fr}
 .relay-numbers>div:first-child{grid-column:span 2}
 .relay-body .btn{padding-inline:10px}
 .relay-row .text-btn,.relay-row b{font-size:12px}
 .relay-symbol{width:32px;height:32px}
 .relay-body,.relay-form{gap:13px}
}
</style>
