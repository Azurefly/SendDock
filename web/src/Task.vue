<script setup>
import {computed} from 'vue'
import {ArrowRight,ChevronDown,CheckCircle2,Clock3,ArrowDownToLine,ArrowUpFromLine,AlertCircle,FolderOpen,RotateCw,XCircle,Copy,HardDrive,ShieldCheck,OctagonX,Users} from 'lucide-vue-next'
import {bytes,when,info,percent,targetStatus,rate} from './model'
import FileMark from './FileMark.vue'
import DeviceIcon from './DeviceIcon.vue'
const props=defineProps({job:Object,device:Function,now:Number,me:Object,open:Boolean,demo:Boolean})
const emit=defineEmits(['toggle','action','copy'])
const state=computed(()=>info(props.job,props.device,props.now))
const mine=computed(()=>props.job.from===props.me.id)
const active=computed(()=>['queued','uploading','stored'].includes(props.job.stage))
const icon=computed(()=>({done:CheckCircle2,waiting:Clock3,running:props.job.storedAt?ArrowDownToLine:ArrowUpFromLine,issue:AlertCircle,ended:OctagonX})[state.value.group])
const canRetry=computed(()=>props.job.deliveries.some(t=>t.state==='failed'&&(mine.value||props.me.owner||t.device===props.me.id)))
function devRate(t){
 const d=props.device(t.device)
 return d.paused||props.now-d.lastSeen>25000?'':rate(t,props.job,props.now)
}
function name(id){return props.device(id).name}
</script>
<template>
 <article class="task" :class="{expanded:open}">
  <button type="button" class="task-summary" :aria-expanded="open" @click="emit('toggle')">
   <span class="file-data"><FileMark :name="job.name"/><span class="clip">
    <strong class="ellipsis" :title="job.name">{{job.name}}</strong>
    <span class="secondary">{{bytes(job.size)}}<span class="mobile-time"> · {{when(job.created)}}</span></span>
   </span></span>
   <span class="direction" :title="name(job.from)+' → '+job.to.map(name).join('、')">
    <span class="ellipsis">{{name(job.from)}}</span><ArrowRight :size="14"/>
    <span class="ellipsis" v-if="job.to.length===1">{{name(job.to[0])}}</span><span v-else class="inline"><Users :size="14"/>{{job.to.length}} 台设备</span>
   </span>
   <span class="phase" :class="state.group">
    <span class="status-line"><component :is="icon" :size="15"/>{{state.label}}<b v-if="state.pct!==null">{{state.pct}}%</b></span>
    <span class="track" v-if="state.pct!==null"><span :style="{width:state.pct+'%'}"/></span>
    <span class="secondary" v-else-if="state.detail">{{state.detail}}</span>
   </span>
   <span class="time">{{when(job.created)}}</span><ChevronDown :size="16" class="chevron"/>
  </button>
  <div class="task-detail" v-if="open">
   <div class="job-note" :class="{good:job.storedAt&&active}">
    <ShieldCheck :size="16"/>
    <span v-if="job.stage==='completed'">收件端已校验并保存密文，暂存副本已释放。</span>
    <span v-else-if="!active">任务已结束，已送达的文件会保留在接收端。</span>
    <span v-else-if="job.storedAt">{{demo?'已保存到本机体验暂存区。':'传输中心已确认保存，'+name(job.from)+' 可以关机。'}}未签收文件将保留至 {{when(job.expires,true)}}。</span>
    <span v-else>还未获得暂存确认，请保持 {{name(job.from)}} 在线。</span>
   </div>
   <div class="errline" v-if="job.localError">{{job.localError}}</div>
   <div class="lane" v-if="active||job.storedAt">
    <span class="lane-name"><HardDrive :size="17"/><span>上传至暂存区</span></span>
    <span class="track" :class="{complete:job.storedAt}"><span :style="{width:percent(job.offset,job.bytes)+'%'}"/></span>
    <span>{{job.storedAt?'已确认':percent(job.offset,job.bytes)+'%'}}</span>
   </div>
   <div class="receipt" v-if="job.stage==='uploading'&&rate(job,job,now)">{{rate(job,job,now)}}</div>
   <div v-for="t in job.deliveries" :key="t.device" class="delivery">
    <div class="lane">
     <span class="lane-name"><DeviceIcon :device="device(t.device)"/><span>{{name(t.device)}}</span></span>
     <span class="track" :class="{complete:t.state==='saved'}"><span :style="{width:percent(t.offset,job.bytes)+'%'}"/></span>
     <span>{{targetStatus(t,device(t.device),job,now)}}<span v-if="t.state==='receiving'"> · {{percent(t.offset,job.bytes)}}%</span></span>
    </div>
    <div class="receipt" v-if="t.state==='receiving'&&devRate(t)">{{devRate(t)}}</div>
    <div v-if="t.error&&t.state==='failed'" class="errline">{{t.error}}</div>
    <div class="receipt" v-if="t.state==='saved'">
     <span>{{when(t.updated,true)}} · 密文已签收</span>
     <button v-if="t.device===me.id&&!demo" @click="emit('action','export',job.id)" class="text-btn"><FolderOpen :size="15"/>导出明文</button>
    </div>
   </div>
   <div class="details-foot">
    <button @click="emit('copy',job.id)" class="text-btn subtle" title="复制完整任务 ID"><Copy :size="13"/>任务 {{job.id.slice(0,8)}}</button>
    <div class="inline">
     <button v-if="canRetry||job.localError" class="text-btn" @click="emit('action',job.localError?'wake':'retry',job.id)"><RotateCw :size="14"/>重试</button>
     <button v-if="active&&(me.owner||mine)" @click="emit('action',job.stage==='queued'?'forget':'cancel',job.id)" class="text-btn danger"><XCircle :size="14"/>取消传输</button>
    </div>
   </div>
  </div>
 </article>
</template>
