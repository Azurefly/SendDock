<script setup>
import {ref,computed,onMounted,onBeforeUnmount,shallowRef} from 'vue'
import {
  ArrowRight,ArrowDownLeft,ArrowUpRight,ArrowLeftRight,ArrowUpFromLine,
  Search,ChevronDown,Plus,FolderOpen,Settings2,ShieldCheck,X,Check,
  WifiOff,Server,HardDrive,RefreshCw,FilePlus2,Inbox,Copy,Trash2,
  Pause,Play,PanelLeft,CloudOff,Power,LoaderCircle,FileText,KeyRound,
  CalendarDays,Ellipsis,LockKeyhole,LockKeyholeOpen,Fingerprint,ShieldAlert,Archive
} from 'lucide-vue-next'
import Plane from './Plane.vue'
import DeviceIcon from './DeviceIcon.vue'
import Task from './Task.vue'
import Panel from './Panel.vue'
import RelayPanel from './RelayPanel.vue'
import FileMark from './FileMark.vue'
import {api,send,stream} from './api'
import {bytes,when,mergeJobs,phase,platform,retention} from './model'

const boot=ref(null), data=shallowRef(null), view=ref(''), now=ref(Date.now())
const pair=ref({name:'',code:'',server:'',private:''})
const menu=ref('all'), tab=ref('all'), filter=ref(''), day=ref(''), search=ref(''), expanded=ref(''), pageSize=ref(24)
const panel=ref(''), busy=ref(false), offline=ref(''), problem=ref(''), notification=ref(''), stopped=ref(false)
const modalError=ref(''), invitation=ref(null), confirmBox=ref(null)
const targets=ref([]), selections=ref([]), drag=ref(false), progress=ref(0), processing=ref('')
const searchEl=ref(null), picker=ref(null), sidebarOpen=ref(false)
const initial=ref(true)
const password=ref(''),repeat=ref(''),waiting=ref(null),verified=ref(false),archive=ref([]),exported=ref(''),chosen=ref(null),archQuery=ref('')
const archiveResults=computed(()=>archive.value.filter(x=>[x.name,x.sender,x.id].some(v=>v.toLowerCase().includes(archQuery.value.trim().toLowerCase()))))
const systemAuth=computed(()=>boot.value?.method==='mac-keychain')
let locking=false
function resetSecrets(){password.value='';repeat.value='';pair.value.code='';invitation.value=null;verified.value=false}
async function lockUI(localOnly=false){
 if(!boot.value?.paired||boot.value.demo||boot.value.locked)return
 boot.value.locked=true;generation++;cancelStream?.abort()
 panel.value='';nav();data.value=null;view.value='';modalError.value='';notification.value='';waiting.value=null
 confirmBox.value=null;archive.value=[];archQuery.value='';chosen.value=null;exported.value='';selections.value=[];targets.value=[];offline.value=''
 drag.value=false;seenPicks.clear();resetSecrets()
 if(!localOnly){
   locking=true
   try{await api('lock','',{})}
   catch{problem.value='无法确认锁定。请退出本机客户端，重新打开后再检查。'}
   finally{locking=false}
 }
}
// The local desktop owns the session across tabs, reloads and hidden
// windows. Restoring a window only checks the existing authorization.
async function syncSession(){
 if(document.hidden||stopped.value||locking||busy.value||!boot.value?.paired||boot.value.demo||problem.value)return
 const g=generation
 try{
  const current=await api('bootstrap','')
  if(g!==generation||locking||busy.value||stopped.value)return
  if(current.locked){if(!boot.value.locked)await lockUI(true);return}
  if(boot.value.locked){
    resetSecrets();modalError.value='';initial.value=true;boot.value=current
    await refresh();subscribe()
  }else schedule()
 }catch{
  if(g===generation&&!stopped.value){await lockUI(true);problem.value='本机客户端已断开，请重新打开 SendDock。'}
 }
}
async function unlock(){
 if(busy.value||locking)return
 busy.value=true;modalError.value=''
 try{
   const task=api('unlock','',{pass:password.value})
   password.value=''
   await task
   initial.value=true
   await initialize()
 }catch(e){modalError.value=e.message}
 finally{password.value='';busy.value=false}
}
async function openArchive(){
 archQuery.value='';archive.value=[];show('archive');busy.value=true
 try{const a=await api('archive',activeView());if(!boot.value.locked)archive.value=a}
 catch(e){if(e.status===423)lockUI(true);else modalError.value=e.message}
 finally{busy.value=false}
}
function askExport(file){
 chosen.value=file;password.value='';exported.value='';show('export')
}
async function exportFile(){
 if(busy.value||!chosen.value)return
 busy.value=true;modalError.value=''
 try{
  const result=await api('export',activeView(),{id:chosen.value.id})
  if(!boot.value.locked){exported.value=result.path;await refresh()}
 }catch(e){if(e.status===423)lockUI(true);else modalError.value=e.message}
 finally{password.value='';busy.value=false}
}
function nativeLock(){lockUI(true)}
function resumePage(e){if(e.persisted)window.location.reload()}
let timer,refreshTimer,toastTimer,cancelStream,stopUpload,getting=false,scheduled=false,generation=0
const snap=computed(()=>data.value?.snapshot)
const devices=computed(()=>snap.value?.devices||[])
const self=computed(()=>snap.value?.self||'')
const deviceMap=computed(()=>new Map(devices.value.map(d=>[d.id,d])))
const dev=id=>deviceMap.value.get(id)||{id,name:'已撤销设备',revoked:true}
const me=computed(()=>dev(self.value))
const others=computed(()=>devices.value.filter(d=>d.id!==self.value&&!d.revoked))
const online=d=>!d.revoked&&d.lastSeen&&now.value-d.lastSeen<25000
const devStatus=d=>d.revoked?'已撤销':!online(d)?'离线':d.paused?'暂停接收':'在线'
const mood=d=>!online(d)?'offline':d.paused?'pause':'online'
const jobs=computed(()=>snap.value?mergeJobs(snap.value,data.value.pending):[])
const scope=computed(()=>jobs.value.filter(j=>{
  if(menu.value==='sent'&&j.from!==self.value||menu.value==='inbox'&&!j.to.includes(self.value))return false
  if(filter.value&&j.from!==filter.value&&!j.to.includes(filter.value))return false
  if(day.value){
    const d=new Date(j.created)
    if(day.value!==new Date(d.getTime()-d.getTimezoneOffset()*60000).toISOString().slice(0,10))return false
  }
  const q=search.value.trim().toLowerCase()
  return !q||[j.name,j.id,dev(j.from).name,...j.to.map(id=>dev(id).name)].some(n=>n.toLowerCase().includes(q))
}))
const visible=computed(()=>scope.value.filter(j=>tab.value==='all'||phase(j)===tab.value))
const tabs=computed(()=>[
 ['all','全部'],['running','传输中'],['waiting','待接收'],['done','已送达'],['issue','异常'],['ended','已结束']
].map(([id,label])=>({id,label,count:id==='all'?scope.value.length:scope.value.filter(j=>phase(j)===id).length})).filter(t=>t.id!=='ended'||t.count||t.id===tab.value))
const navigation=[
 {key:'all',label:'全部传输',icon:ArrowLeftRight},
 {key:'sent',label:'我发送的',icon:ArrowUpRight},
 {key:'inbox',label:'我接收的',icon:ArrowDownLeft}
]
const heading=computed(()=>filter.value?dev(filter.value).name:menu.value==='all'?'传输中心':navigation.find(n=>n.key===menu.value).label)
const selectedNames=computed(()=>targets.value.map(id=>dev(id).name).join('、'))
const pendingMine=computed(()=>jobs.value.filter(j=>j.from===self.value&&['queued','uploading'].includes(j.stage)).length)
const unclaimed=computed(()=>jobs.value.filter(j=>j.stage==='stored'&&j.deliveries.some(t=>t.device===self.value&&['waiting','receiving','failed'].includes(t.state))).length)
const devRoute=d=>({private:'Tailscale 优先地址',public:'HTTPS 入口',loopback:'本机回环'}[d.route]||'')
const route=computed(()=>boot.value?.demo?'本机体验':data.value?.private&&data.value?.endpoint===data.value.private?'优先地址':'HTTPS')
const seenPicks=new Set()
const activeView=()=>view.value
function toast(t){notification.value=t;clearTimeout(toastTimer);toastTimer=setTimeout(()=>notification.value='',4200)}
function close(){
  if(busy.value)return
  if(panel.value==='send'){for(const f of selections.value)if(f.pick)api('action',activeView(),{action:'unpick',id:f.pick}).catch(()=>{});selections.value=[]}
  panel.value='';modalError.value='';confirmBox.value=null;archive.value=[];chosen.value=null;exported.value='';resetSecrets()
}
function show(id){modalError.value='';panel.value=id;sidebarOpen.value=false}
function nav(n='all',id=''){
 menu.value=n;filter.value=id;tab.value='all';day.value='';search.value='';expanded.value='';sidebarOpen.value=false;pageSize.value=24
}
function selectTab(id){tab.value=id;expanded.value='';pageSize.value=24}
async function copy(text){
 try{await navigator.clipboard.writeText(text);toast('已复制到剪贴板')}
 catch{toast('浏览器限制了复制，请选择内容后手动复制')}
}
function schedule(){
 if(refreshTimer||stopped.value)return
 refreshTimer=setTimeout(()=>{refreshTimer=null;refresh()},350)
}
function attachPicks(){
 const incoming=(data.value?.picks||[]).filter(p=>!seenPicks.has(p.id))
 if(incoming.length&&panel.value==='send'&&!busy.value){
  for(const p of incoming){if(!selections.value.some(f=>f.pick===p.id))selections.value.push({...p,pick:p.id});seenPicks.add(p.id)}
 }else if(incoming.length&&!panel.value&&!busy.value){
  incoming.forEach(p=>seenPicks.add(p.id))
  compose()
 }
}
async function refresh(){
 if(getting){scheduled=true;return}
 if(!boot.value?.paired||boot.value.locked||stopped.value)return
 getting=true
 const g=generation
 try{
  const result=await api('state',activeView())
  if(g!==generation)return
  if(result.waiting){waiting.value=result;offline.value='';return}
  waiting.value=null;data.value=result;now.value=result.snapshot.now;offline.value=''
  if(!view.value&&boot.value?.demo)view.value=result.snapshot.self
  if(filter.value&&dev(filter.value).revoked)nav()
  targets.value=targets.value.filter(id=>!dev(id).revoked)
  attachPicks()
 }catch(e){
  if(g===generation&&!stopped.value){
   if(e.status===423)lockUI(true)
   else if(e.disconnected){await lockUI(true);problem.value=e.message}
   else {offline.value=e.message;if(e.status===401){data.value=null;waiting.value=null;if(panel.value!=='relay')panel.value=''}}
  }
 }
 finally{getting=false;initial.value=false;if(scheduled){scheduled=false;schedule()}}
}
function subscribe(){
 cancelStream?.abort()
 cancelStream=new AbortController()
 stream(activeView(),cancelStream.signal,schedule,()=>lockUI(true))
}
async function initialize(){
 try{
  problem.value=''
  boot.value=await api('bootstrap','')
  if(boot.value.paired){if(!boot.value.locked){await refresh();subscribe()}}
  else {pair.value.name=boot.value.suggested||'';pair.value.server=boot.value.defaultServer||''}
 }catch(e){problem.value=e.message}
}
async function switchTo(id){
 if(!boot.value.demo||id===view.value)return
 close();view.value=id;generation++;nav();data.value=null;initial.value=true
 await refresh();subscribe()
}
async function doPair(){
 busy.value=true;modalError.value=''
 try{
   if(!boot.value.system&&password.value!==repeat.value)throw new Error('两次输入的本机口令不一致')
   const paired=await api('pair','',{...pair.value,pass:password.value})
   resetSecrets()
   await initialize()
   if(paired?.notice&&boot.value?.locked)modalError.value=paired.notice
 }catch(e){modalError.value=e.message}finally{resetSecrets();busy.value=false}
}
async function reapply(){
 busy.value=true;modalError.value=''
 try{await api('reapply','',{code:pair.value.code});await refresh()}
 catch(e){modalError.value=e.message}finally{pair.value.code='';busy.value=false}
}
async function invite(){
 busy.value=true;modalError.value=''
 try{const inv=await api('invite',activeView(),{});if(!boot.value.locked)invitation.value=inv}catch(e){modalError.value=e.message}finally{busy.value=false}
}
const cautions={
 approve:['批准加入','这台设备将看到全局进度和设备名。它只能读取发给自己的文件，请当面核对两端指纹。','核验并批准'],
 reject:['拒绝本次申请','这次申请将失效，新电脑需要使用新的配对码重新申请。','拒绝申请'],
 cancel:['取消传输','未接收的投递会终止并释放暂存副本。已保存的文件和发送端原件会保留。','取消传输'],
 forget:['移出本机队列','同时取消已创建的上传。不会删除原文件。','移出队列'],
 revoke:['撤销设备','这台设备将失去访问权限，未完成的接收会取消。已接收的文件不会被远程删除。','撤销设备'],
 quit:['退出 SendDock','退出后本机暂停收发，下次启动时继续。再次启动需要重新解锁。','退出程序']
}
function action(kind,id='',paused=false){
 if(kind==='export'){askExport(jobs.value.find(j=>j.id===id));return}
 if(cautions[kind]){
  verified.value=false;password.value='';invitation.value=null
  const pending=snap.value?.approvals?.find(a=>a.id===id)
  confirmBox.value={kind,id,labels:cautions[kind],fingerprint:pending?.fingerprint,name:pending?.name||(kind==='revoke'?dev(id).name:jobs.value.find(j=>j.id===id)?.name)}
  show('confirm');return
 }
 execute(kind,id,paused)
}
async function execute(kind,id='',paused=false){
 if(busy.value)return
 busy.value=true;modalError.value=''
 try{
  if(kind==='quit'){
   await api('quit',activeView(),{})
   stopped.value=true;await lockUI(true);cancelStream?.abort();panel.value='';return
  }
  await api('action',activeView(),{action:kind,id,paused,fingerprint:confirmBox.value?.fingerprint,pass:password.value})
  if(panel.value==='confirm')panel.value=''
  if(kind!=='folder'&&kind!=='unpick')toast(({approve:'新设备已加入',reject:'已拒绝申请',wake:'已通知本机重试上传',pause:paused?'本机已暂停接收':'已恢复自动接收',cancel:'任务已取消',retry:'已加入重试队列',revoke:'已撤销设备',forget:'已移出队列'})[kind]||'操作完成')
  await refresh()
 }catch(e){if(e.status===423)lockUI(true);else if(panel.value)modalError.value=e.message;else toast(e.message)}
 finally{password.value='';busy.value=false}
}
function compose(files=[],useSample=false){
 if(!snap.value||busy.value)return
 if(panel.value!=='send'){
  const id=filter.value
  targets.value=id&&!dev(id).revoked?[id]:others.value.length===1?[others.value[0].id]:[]
  selections.value=(data.value.picks||[]).map(p=>({...p,pick:p.id}))
 }
 if(useSample)selections.value.push({name:'试收文件.txt',sample:true})
 for(const f of files)selections.value.push({name:f.name,size:f.size,source:f})
 show('send')
}
async function removeFile(i){
 const [f]=selections.value.splice(i,1)
 if(f.pick)await execute('unpick',f.pick)
}
function choose(ev){const files=Array.from(ev.target.files);ev.target.value='';if(files.length)compose(files)}
function drop(ev){
 drag.value=false
 if(!snap.value||busy.value)return
 if(Array.from(ev.dataTransfer.items).some(i=>i.webkitGetAsEntry?.()?.isDirectory)){
  const msg='文件夹请通过系统“发送到”或 senddock send 命令发送，也可以先压缩。'
  if(panel.value)modalError.value=msg;else toast(msg)
  return
 }
 if(ev.dataTransfer.files.length)compose(Array.from(ev.dataTransfer.files))
}
function dragover(ev){if(ev.dataTransfer.types.includes('Files')&&snap.value&&!busy.value)drag.value=true}
async function submit(){
 if(!targets.value.length||!selections.value.length||busy.value)return
 const ids=targets.value.slice()
 busy.value=true;modalError.value='';stopUpload=new AbortController()
 let count=0
 try{
  while(selections.value.length){
   const f=selections.value[0];processing.value=f.name;progress.value=0
   await send(f,ids,activeView(),n=>progress.value=n,stopUpload.signal)
   count++;selections.value.shift()
  }
  panel.value='';nav();toast(count+' 个文件已加入加密发送队列')
 }catch(e){modalError.value=(count?count+' 项已入队。':'')+e.message}
 finally{busy.value=false;processing.value='';await refresh()}
}
function shortcut(e){
 if((e.metaKey||e.ctrlKey)&&e.key.toLowerCase()==='k'&&searchEl.value&&!panel.value){e.preventDefault();searchEl.value.focus()}
 if(e.key==='Escape'){drag.value=false;sidebarOpen.value=false}
}
onMounted(()=>{
 initialize()
 window.addEventListener('keydown',shortcut)
 window.addEventListener('dragover',preventDrag)
 window.addEventListener('drop',preventDrop)
 timer=setInterval(()=>{now.value+=1000},1000)
 document.addEventListener('visibilitychange',syncSession)
 window.addEventListener('senddock-lock',nativeLock)
 window.addEventListener('focus',syncSession)
 window.addEventListener('pageshow',resumePage)
})
function preventDrag(e){e.preventDefault();dragover(e)}
function preventDrop(e){e.preventDefault();drop(e)}
onBeforeUnmount(()=>{
 document.removeEventListener('visibilitychange',syncSession)
 window.removeEventListener('senddock-lock',nativeLock)
 window.removeEventListener('focus',syncSession)
 window.removeEventListener('pageshow',resumePage)
 clearInterval(timer);clearTimeout(toastTimer);cancelStream?.abort();window.removeEventListener('keydown',shortcut);window.removeEventListener('dragover',preventDrag);window.removeEventListener('drop',preventDrop)})
</script>

<template>
 <main v-if="stopped||problem||!boot||boot.locked||!boot.paired||!snap" class="cover">
  <div v-if="stopped||problem" class="center-message">
   <img src="/mark.svg" width="48" alt=""><h2>{{stopped?'已退出 SendDock':'无法连接本机客户端'}}</h2>
   <p>{{stopped?'可以关闭这个页面。':problem}}</p>
  </div>
  <form v-else-if="boot?.locked" class="pair-form unlock" @submit.prevent="unlock">
   <div class="brand"><img src="/mark.svg" width="34" alt="">SendDock</div>
   <span class="lock-spot"><LockKeyhole :size="31"/></span>
   <h1>解锁传输中心</h1>
   <p>{{systemAuth?'通过 Touch ID 或 Mac 登录密码验证身份。':'输入此设备的独立口令，查看传输记录。'}}<br>收发、查看和导出只需解锁一次。关窗后仍然有效，手动锁定或退出客户端后失效。</p>
   <label v-if="!systemAuth">本机口令<input v-model="password" type="password" required autocomplete="off" autofocus></label>
   <p class="errline" v-if="modalError" role="alert">{{modalError}}</p>
   <button class="btn primary fill" :disabled="busy"><LoaderCircle v-if="busy" :size="17" class="spin"/><Fingerprint v-else :size="18"/>{{busy?'正在验证…':systemAuth?'使用系统身份验证':'解锁'}}</button>
   <button type="button" class="text-btn subtle" @click="execute('quit')">退出客户端</button>
  </form>
  <form class="pair-form unlock" v-else-if="waiting?.invalid&&!offline" @submit.prevent="reapply">
   <div class="brand"><img src="/mark.svg" width="34" alt="">SendDock</div>
   <h1>申请已失效</h1><p>请在原管理员电脑上生成一个新配对码，再为 {{waiting.name}} 提交申请。</p>
   <label>新配对码<input type="password" v-model.trim="pair.code" required autocomplete="one-time-code"></label>
   <p class="errline" v-if="modalError">{{modalError}}</p>
   <button class="btn primary fill" :disabled="busy">重新申请</button>
  </form>
  <div class="pair-form unlock" v-else-if="waiting&&!offline">
   <div class="brand"><img src="/mark.svg" width="34" alt="">SendDock</div>
   <span class="lock-spot"><Fingerprint :size="35"/></span>
   <h1>等待管理员批准</h1><p>在管理员电脑上打开「我的设备」，核对 {{waiting.name}} 的设备指纹，确认一致再批准。</p>
   <code class="fingerprint">{{waiting.fingerprint}}</code>
   <button class="btn primary fill" @click="refresh"><RefreshCw :size="16"/>检查批准状态</button>
   <button class="text-btn subtle" @click="lockUI()">锁定窗口</button>
  </div>
  <form v-else-if="boot&&!boot.paired" class="pair-form" @submit.prevent="doPair">
   <div class="brand"><img src="/mark.svg" width="34" alt="">SendDock</div>
   <h1>连接你的传输中心</h1>
   <p>配对一次，就能在这台电脑上发送文件、自动接收和查看全部任务。</p>
   <label>本机名称<input v-model.trim="pair.name" required placeholder="例如：随身 Mac" autocomplete="off"></label>
   <label>服务地址<input v-model.trim="pair.server" type="url" required placeholder="https://send.example.com" spellcheck="false"></label>
   <label>一次性配对码<input v-model.trim="pair.code" type="password" required placeholder="15 分钟内有效" autocomplete="one-time-code"></label>
   <details><summary>配对码在哪里？</summary><p>请在管理员设备的「我的设备」中生成 26 位一次性配对码。下载码只用于下载安装包。</p></details>
   <template v-if="!boot.system">
    <label>设置本机口令<input v-model="password" type="password" minlength="14" maxlength="1024" required placeholder="至少 14 个字符" autocomplete="new-password"></label>
    <label>确认口令<input v-model="repeat" type="password" required autocomplete="new-password"></label>
    <p>请把独立口令保存在密码管理器中。丢失口令后，服务器无法恢复你的加密文件。</p>
   </template>
   <details><summary>可选 · Tailscale 优先地址</summary><p>仅填写指向同一服务的私网 HTTPS 地址。无法连接时尝试上面的服务地址。</p><input aria-label="Tailscale 优先地址" v-model.trim="pair.private" placeholder="https://nas.example.ts.net" type="url"></details>
   <p v-if="boot.inbox" class="inbox-hint">加密收件箱 {{boot.inbox}}</p>
   <p class="errline" v-if="modalError" role="alert">{{modalError}}</p>
   <button class="btn primary fill" :disabled="busy">{{busy?'正在连接…':'配对此设备'}}<ArrowRight :size="17"/></button>
   <p class="muted inline"><LockKeyhole :size="14"/>设备私钥仅保存在本机</p>
  </form>
  <div v-else-if="offline" class="center-message"><CloudOff :size="34"/><h2>暂时无法访问传输中心</h2><p>{{offline}}</p><button class="btn" @click="refresh"><RefreshCw :size="16"/>重新连接</button><button class="btn" @click="openArchive"><Archive :size="16"/>查看本机加密收件</button><button v-if="!boot.demo" class="btn" @click="show('relay')"><Server :size="16"/>中转服务器</button><p v-if="modalError" class="errline">{{modalError}}</p><button class="text-btn subtle" @click="execute('quit')">退出客户端</button></div>
  <div v-else class="center-message"><LoaderCircle class="spin" :size="26"/>正在连接传输中心</div>
 </main>
 <div v-else class="shell" @dragleave="e=>{if(!e.relatedTarget)drag=false}">
  <div v-if="sidebarOpen" class="scrim" @click="sidebarOpen=false"></div>
  <aside :class="{shown:sidebarOpen}">
   <div class="brand"><img src="/mark.svg" width="33" height="33" alt="">SendDock<span class="demo" v-if="boot.demo">体验</span></div>
   <button class="identity" @click="show(boot.demo?'switch':'settings')" :title="boot.demo?'切换体验设备':'本机设置'">
    <span class="device-avatar"><DeviceIcon :device="me"/></span>
    <span class="clip"><b class="ellipsis">{{me.name}}</b>
     <span class="identity-sub"><i :class="['dot',offline?'offline':data.paused?'pause':'online']"/>{{boot.demo?'切换体验设备':data.paused?'已暂停接收':platform(me.platform)+' · 本机'}}</span>
    </span>
    <ChevronDown :size="15"/>
   </button>
   <nav>
    <button v-for="n in navigation" :key="n.key" :class="{active:menu===n.key&&!filter}" @click="nav(n.key)">
     <component :is="n.icon" :size="18"/>{{n.label}}<span v-if="n.key==='inbox'&&unclaimed" class="count">{{unclaimed}}</span>
    </button>
   </nav>
   <div class="device-heading">
    <button @click="show('devices')">我的设备 <span>{{devices.filter(d=>!d.revoked).length}}</span></button>
    <button class="icon-btn" :title="boot.demo||!me.owner?'管理设备':'添加设备'" :aria-label="boot.demo||!me.owner?'管理设备':'添加设备'" @click="show('devices')">
     <Plus v-if="me.owner&&!boot.demo" :size="18"/><Ellipsis v-else :size="17"/>
    </button>
   </div>
   <div class="other-devices">
    <button v-for="d in others" :key="d.id" :class="{active:filter===d.id}" :title="d.name+' · '+devStatus(d)" @click="nav('all',d.id)">
     <DeviceIcon :device="d"/><span class="ellipsis">{{d.name}}</span>
     <Pause v-if="online(d)&&d.paused" class="pause-icon" :size="15" aria-label="暂停接收"/>
     <i v-else :class="['dot',mood(d)]" :aria-label="devStatus(d)"/>
    </button>
    <button v-if="!others.length&&me.owner" @click="show('devices')" class="text-btn"><Plus :size="16"/>配对其他设备</button>
   </div>
   <div class="aside-bottom">
    <div class="storage"><div><HardDrive :size="16"/>{{boot.demo?'本机暂存区':'中转暂存区'}}</div>
     <span class="track"><span :style="{width:Math.min(100,snap.used*100/snap.quota)+'%'}"/></span><div class="secondary">{{bytes(snap.used)}} / {{bytes(snap.quota)}}</div>
     <div class="secondary" v-if="snap.free>=0">可用 {{bytes(Math.max(0,snap.free-(snap.reserve||0)))}} · 已扣除预留</div>
    </div>
    <button v-if="!boot.demo" @click="show('relay')"><Server :size="18"/>中转服务器</button>
    <button @click="show('settings')"><Settings2 :size="18"/>设置</button>
   </div>
  </aside>
  <main class="work">
   <header>
    <div class="title-wrap">
     <button class="icon-btn hamburger" aria-label="显示侧边栏" @click="sidebarOpen=true"><PanelLeft :size="20"/></button>
     <h1 class="ellipsis">{{heading}}</h1>
     <span v-if="!offline" class="connected"><i class="dot online"/>已连接</span>
    </div>
    <div class="toolbar">
     <label class="search"><Search :size="17"/><input ref="searchEl" v-model="search" placeholder="搜索文件或设备" aria-label="搜索文件或设备">
      <button v-if="search" aria-label="清空搜索" @click="search=''" class="icon-btn"><X :size="15"/></button><kbd v-else>{{me.platform==='darwin'?'⌘ K':'Ctrl K'}}</kbd>
     </label>
     <button class="btn inbox" @click="openArchive" title="本机收到的加密文件"><Archive :size="17"/>加密收件箱</button>
     <button class="icon-btn" v-if="!boot.demo" @click="lockUI()" title="锁定传输中心" aria-label="锁定传输中心"><LockKeyhole :size="18"/></button>
    </div>
   </header>
   <div class="notice error-banner" v-if="offline"><WifiOff :size="17"/><span>连接中断，显示最近一次结果。{{offline}}</span><button @click="refresh" class="text-btn">重连</button></div>
   <div v-if="data.moving" class="notice" role="status"><LoaderCircle class="spin" :size="17"/><span>正在迁移中转服务器，收发将在切换后自动继续。</span><button class="text-btn" @click="show('relay')">查看进度</button></div>
   <div class="notice approvals" v-if="snap.approvals?.length"><Fingerprint :size="18"/><span>有 {{snap.approvals.length}} 台新设备正在等待批准。请核对指纹。</span><button class="text-btn" @click="show('devices')">查看申请</button></div>
   <div class="notice" v-if="data.paused"><Pause :size="16"/><span>当前设备已暂停自动接收。{{unclaimed?'有 '+unclaimed+' 个待收件任务。':''}}</span><button class="text-btn" @click="action('pause','',false)"><Play :size="14"/>恢复接收</button></div>
   <section class="dropbox" :class="{dragging:drag}" :aria-label="drag?'松开以添加文件':'发送文件'">
    <Plane/>
    <div class="drop-text">
     <h2>{{drag?'松开鼠标添加文件':filter?'发送给 '+dev(filter).name:'拖入文件，发送到其他设备'}}</h2>
     <p>本机加密<span>·</span>支持多选设备<span>·</span>离线自动暂存</p>
    </div>
    <div class="send-buttons">
     <button class="btn primary" @click="!others.length?show('devices'):picker.click()" :disabled="!!offline"><Plus :size="19"/>{{!others.length?'配对设备':'选择文件'}}</button>
     <button class="text-btn sample" v-if="boot.demo" @click="compose([],true)"><FileText :size="14"/>试发示例文件</button>
    </div>
   </section>
   <input ref="picker" type="file" hidden multiple @change="choose">
   <div class="safety" v-if="pendingMine"><ArrowUpFromLine :size="15"/>还有 {{pendingMine}} 个文件未确认暂存，请保持本机在线。</div>
   <div class="safety ok" v-else-if="jobs.some(j=>j.from===self&&j.stage==='stored')"><ShieldCheck :size="15"/>{{boot.demo?'文件已暂存到本机。切换到收件设备并恢复接收，即可验证送达。':'本机发送的文件已确认暂存，可以关机。接收端上线后会自动领取。'}}</div>
   <div class="tabs-bar">
    <div class="tabs">
     <button v-for="t in tabs" :key="t.id" :class="{selected:tab===t.id}" @click="selectTab(t.id)">{{t.label}}<span v-if="t.count">{{t.count}}</span></button>
    </div>
    <div class="date">
     <label :class="{chosen:day}"><CalendarDays :size="15"/><span>{{day||'日期'}}</span><input type="date" v-model="day" aria-label="筛选发送日期"></label>
     <button v-if="day" class="icon-btn" aria-label="清除日期" @click="day=''"><X :size="15"/></button>
    </div>
   </div>
   <section v-if="visible.length" class="tasklist">
    <div class="columns"><span>文件</span><span>发送端与接收端</span><span>状态</span><span>发送时间</span><span/></div>
    <Task v-for="j in visible.slice(0,pageSize)" :key="j.id" :job="j" :demo="boot.demo" :device="dev" :me="me" :now="now" :open="expanded===j.id" @toggle="expanded=expanded===j.id?'':j.id" @action="action" @copy="copy"/>
    <button v-if="visible.length>pageSize" class="show-more" @click="pageSize+=24">再显示 {{Math.min(24,visible.length-pageSize)}} 条</button>
   </section>
   <div v-else class="empty">
    <Inbox :size="30"/><h3>{{jobs.length?'没有符合条件的传输':'还没有传输记录'}}</h3>
    <p>{{jobs.length?'试试其他状态、关键词或日期。':others.length?'在上方选择文件，收发进度会显示在这里。':'先配对另一台设备，再向它发送文件。'}}</p>
    <button class="text-btn" v-if="jobs.length" @click="nav()">查看全部</button>
   </div>
   <div class="foot"><span class="inline"><ShieldCheck :size="14"/>{{boot.demo?'本机体验 · 所有文件仅在这台电脑上收发':'加密收件 · 仅在确认导出时生成明文'}}</span><button class="text-btn subtle" @click="show('devices')">管理设备 <ArrowRight :size="14"/></button></div>
  </main>
  <div class="drag-layer" v-if="drag"><ArrowUpFromLine :size="34"/>松开鼠标添加文件</div>

  <Panel v-if="panel==='send'" title="发送文件" :locked="busy" @close="close">
   <div class="section-head"><b>已选文件 · {{selections.length}}</b>
    <button class="text-btn" :disabled="busy" @click="picker.click()"><FilePlus2 :size="15"/>添加文件</button>
   </div>
   <div class="selection-list">
    <div class="sel-file" v-for="(item,i) in selections" :key="i">
     <FileMark :name="item.name" :folder="item.folder"/><div class="clip"><b class="ellipsis" :title="item.name">{{item.name}}</b>
     <div class="secondary">{{item.folder?'文件夹 · 将打包成 ZIP':item.sample?'由本机生成的文本文件':bytes(item.size)}}</div></div>
     <button class="icon-btn" aria-label="移除文件" v-if="!busy" @click="removeFile(i)"><X :size="16"/></button>
    </div>
    <button v-if="!selections.length" class="text-btn" @click="picker.click()">点击添加文件</button>
   </div>
   <div class="section-head"><b>发送到</b><button v-if="others.length>1" class="text-btn" :disabled="busy" @click="targets=targets.length===others.length?[]:others.map(d=>d.id)">{{targets.length===others.length?'清空':'全选'}}</button></div>
   <div class="choice-list">
    <label v-for="d in others" :key="d.id" :class="['choice',{checked:targets.includes(d.id)}]">
     <input type="checkbox" :value="d.id" v-model="targets" :disabled="busy">
     <DeviceIcon :device="d"/><span class="clip"><b class="ellipsis">{{d.name}}</b>
     <span class="secondary"><i :class="['dot',mood(d)]"/>{{devStatus(d)}}{{d.paused||!online(d)?' · 将暂存':''}}</span></span>
     <span class="check"><Check :size="13" v-if="targets.includes(d.id)"/></span>
    </label>
    <p v-if="!others.length">请先通过“我的设备”配对另一台电脑。</p>
   </div>
   <div class="form-info"><LockKeyhole :size="15"/><span>单文件上限 {{bytes(snap.limit)}}，未签收保留 {{retention(snap.retention)}}。{{boot.demo?'文件仅在本机流转。':'确认暂存后可以关机。'}}</span></div>
   <p v-if="modalError" class="errline" role="alert">{{modalError}}</p>
   <div class="preparing" v-if="busy"><span class="ellipsis">本机加密中 · {{processing}}</span><span class="track"><span :style="{width:progress+'%'}"/></span></div>
   <div class="panel-actions">
    <button class="btn" @click="busy?stopUpload?.abort():close()">{{busy?'停止加入':'取消'}}</button>
    <button class="btn primary" @click="submit" :title="selectedNames" :disabled="busy||!targets.length||!selections.length||!!offline">
     <LoaderCircle v-if="busy" class="spin" :size="15"/>{{busy?'加入队列中':targets.length?'发送到 '+targets.length+' 台设备':'选择接收设备'}}<ArrowRight v-if="!busy" :size="16"/>
    </button>
   </div>
  </Panel>
  <Panel v-if="panel==='devices'||panel==='switch'" :title="panel==='switch'?'切换体验设备':'我的设备'" @close="close">
   <p v-if="boot.demo" class="subline">三个独立客户端都在本机运行。切换设备可查看各自的收件箱，也能查看全部任务。</p>
   <div class="request" v-for="a in snap.approvals" :key="a.id">
    <div class="section-head"><b>{{a.name}} · {{platform(a.platform)}}</b><span class="secondary">待批准</span></div>
    <code>{{a.fingerprint}}</code>
    <div class="panel-actions"><button class="text-btn danger" @click="action('reject',a.id)">拒绝</button><button class="btn primary minor" @click="action('approve',a.id)">核对指纹</button></div>
   </div>
   <div class="dev-list">
    <div class="dev-item" v-for="d in devices.filter(x=>!x.revoked)" :key="d.id">
     <span class="device-avatar"><DeviceIcon :device="d"/></span>
     <div class="clip"><b class="ellipsis">{{d.name}}{{d.id===self?' · 本机':''}}</b><div class="secondary"><i :class="['dot',mood(d)]"/>{{devStatus(d)}} · {{boot.demo?'体验设备':platform(d.platform)}}{{d.owner?' · 管理员':''}}{{!online(d)?' · '+when(d.lastSeen):''}}</div>
     <div class="secondary" v-if="online(d)">{{devRoute(d)}}{{d.free>=0?' · 可用 '+bytes(d.free):''}}</div></div>
     <button v-if="boot.demo&&d.id!==self" class="btn minor" @click="switchTo(d.id)">切换到此设备</button>
     <Check v-else-if="d.id===self" :size="17" class="checkmark"/>
     <button v-else-if="me.owner&&!boot.demo" class="icon-btn danger" title="撤销设备" aria-label="撤销设备" @click="action('revoke',d.id)"><Trash2 :size="16"/></button>
    </div>
   </div>
   <template v-if="!boot.demo&&me.owner">
    <div v-if="invitation&&invitation.expires>now&&!snap.approvals?.length" class="invitation">
     <div class="section-head"><b>{{invitation.download?'在新电脑打开下载页':'服务地址'}}</b><span class="secondary">{{when(invitation.expires)}} 失效</span></div>
     <div class="server-code"><span>{{data.server}}/</span><button @click="copy(data.server+'/')" class="icon-btn" title="复制服务地址"><Copy :size="16"/></button></div>
     <div v-if="invitation.download" class="ticket"><b>下载码</b><code>{{invitation.download}}</code><button @click="copy(invitation.download)" class="icon-btn" title="复制下载码"><Copy :size="16"/></button></div>
     <div class="section-head"><b>安装后输入一次性配对码</b></div>
     <div class="code"><code>{{invitation.code.match(/.{1,4}/g).join(' ')}}</code><button @click="copy(invitation.code)" class="icon-btn" title="复制配对码"><Copy :size="16"/></button></div>
     <p>核对指纹后再批准。新设备可以查看全局进度，文件名仅对收发双方可见。</p>
    </div>
    <button class="btn primary fill" v-else-if="!snap.approvals?.length" :disabled="busy" @click="invite"><KeyRound :size="16"/>{{invitation?'配对码已过期，重新生成':'添加设备 · 生成配对码'}}</button>
   </template>
   <p v-if="!me.owner&&!boot.demo" class="subline">请在管理员设备上添加或撤销设备。</p>
   <p v-if="modalError" class="errline">{{modalError}}</p>
  </Panel>
  <Panel v-if="panel==='settings'" title="本机设置" @close="close">
   <div class="setting"><div><b>自动接收</b><p>暂停时文件会留在暂存区，期限内可以恢复。</p></div>
    <button role="switch" aria-label="自动接收" :aria-checked="!data.paused" class="switch" @click="action('pause','',!data.paused)" :disabled="busy"><span/></button>
   </div>
   <div class="setting"><div><b>本机加密收件目录</b><p>{{data.inbox}}</p></div><button class="icon-btn" @click="action('folder')" title="打开目录"><FolderOpen :size="18"/></button></div>
   <div v-if="!boot.demo" class="setting"><div><b>本机已解锁</b><p>{{systemAuth?'关闭窗口':'关闭网页'}}后仍保持解锁，直到手动锁定或退出客户端。{{me.owner?'设备授权和服务器迁移需再次验证。':''}}</p></div>
    <button class="btn minor" @click="lockUI()" :disabled="busy"><LockKeyhole :size="15"/>立即锁定</button>
   </div>
   <div class="setting"><div><b>中转服务器 · {{route}}</b><p>{{data.endpoint}}</p><p v-if="data.private">备用地址 {{data.server}}</p></div><button v-if="!boot.demo" class="btn minor" @click="show('relay')"><Server :size="15"/>管理中转</button><Server v-else :size="18"/></div>
   <div class="setting"><div><b>设备 ID</b><p>{{self}}</p></div><button class="icon-btn" @click="copy(self)" title="复制设备 ID"><Copy :size="17"/></button></div>
   <p v-if="modalError" class="errline">{{modalError}}</p>
   <div class="panel-actions split"><span class="secondary">SendDock v{{boot.version}}</span><button class="text-btn danger" @click="action('quit')"><Power :size="15"/>退出客户端</button></div>
  </Panel>
  <Panel v-if="panel==='confirm'&&confirmBox" :title="confirmBox.labels[0]" :locked="busy" @close="close">
   <b class="wrap">{{confirmBox.name}}</b><p class="subline">{{confirmBox.labels[1]}}</p>
   <template v-if="confirmBox.kind==='approve'"><code class="fingerprint">{{confirmBox.fingerprint}}</code>
    <label class="confirm-line"><input type="checkbox" v-model="verified">我已核对新电脑上的完整指纹</label>
   </template>
   <label class="password" v-if="!systemAuth&&['approve','revoke'].includes(confirmBox.kind)">本机口令<input type="password" v-model="password" required autocomplete="off"></label>
   <p v-if="modalError" class="errline">{{modalError}}</p>
   <div class="panel-actions"><button class="btn" :disabled="busy" @click="close">返回</button>
    <button :class="['btn',confirmBox.kind==='approve'?'primary':'negative']" :disabled="busy||confirmBox.kind==='approve'&&!verified" @click="execute(confirmBox.kind,confirmBox.id)">{{confirmBox.labels[2]}}</button></div>
  </Panel>
  <div v-if="notification&&!panel" class="toast" role="status">{{notification}}</div>
  <div v-else-if="notification&&panel" class="sr" role="status">{{notification}}</div>
 </div>
 <RelayPanel v-if="panel==='relay'&&boot?.paired&&!boot.locked&&!boot.demo" :system="systemAuth" @close="close" @refresh="refresh" @lock="lockUI(true)"/>
 <Panel v-if="panel==='archive'" title="加密收件箱" @close="close">
  <p class="subline">收件以密文保存在本机。传输记录过期后仍可在这里导出。</p>
  <label class="archive-search"><Search :size="16"/><input v-model="archQuery" placeholder="搜索本机收件" aria-label="搜索本机收件"></label>
  <div class="archive-list">
   <div v-for="file in archiveResults" :key="file.id" class="dev-item">
    <FileMark :name="file.name"/>
    <div class="clip"><b class="ellipsis" :title="file.name">{{file.name}}</b>
     <div class="secondary">{{file.sender}} · {{bytes(file.size)}} · {{when(file.saved)}}</div>
     <div v-if="file.exported" class="secondary">已导出过明文 · {{when(file.exported)}}</div>
    </div>
    <button class="btn minor" :disabled="busy||boot.demo" @click="askExport(file)"><LockKeyholeOpen :size="14"/>导出明文</button>
   </div>
   <div v-if="!archiveResults.length" class="archive-empty"><LockKeyhole :size="24"/>{{busy?'读取中…':archive.length?'没有匹配的收件':'暂无加密收件'}}</div>
  </div>
  <p class="errline" v-if="modalError">{{modalError}}</p>
  <div class="panel-actions split"><button class="text-btn subtle" @click="execute('folder')"><FolderOpen :size="15"/>查看密文目录</button><button class="btn" @click="close">完成</button></div>
 </Panel>
 <Panel v-if="panel==='export'&&chosen" :locked="busy" :title="exported?'明文副本已导出':'导出明文副本'" @close="close">
  <div class="export-name"><FileMark :name="chosen.name"/><div class="clip"><b class="ellipsis">{{chosen.name}}</b><span class="secondary">{{bytes(chosen.size)}}</span></div></div>
  <template v-if="exported">
   <p class="subline wrap">{{exported}}</p>
   <p class="security-note">本机仍保留加密原件。使用后请妥善处理这个明文副本。</p>
   <div class="panel-actions"><button class="btn" @click="close">完成</button><button class="btn primary" @click="execute('folder',chosen.id)"><FolderOpen :size="16"/>打开导出目录</button></div>
  </template>
  <form v-else @submit.prevent="exportFile">
   <div class="security-note"><ShieldAlert :size="18"/><span>有目录访问权限的人可以读取导出的明文。文件不会自动打开。脚本和常见可执行文件会加上 .download 后缀。<br>{{data?.exportDir||'将保存到本机 SendDock-已解密 目录'}}</span></div>
   <div class="panel-actions"><button type="button" class="btn" :disabled="busy" @click="close">取消</button>
    <button class="btn primary" :disabled="busy"><LoaderCircle v-if="busy" class="spin" :size="16"/><LockKeyholeOpen v-else :size="16"/>{{busy?'正在导出…':'确认导出'}}</button></div>
  </form>
  <p v-if="modalError" class="errline">{{modalError}}</p>
 </Panel>
</template>
