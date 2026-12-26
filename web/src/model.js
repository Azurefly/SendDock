export function bytes(n){
  if(n===undefined||n===null||!Number.isFinite(+n))return '—'
  const units=['B','KB','MB','GB','TB','PB']
  let i=0
  while(n>=1024&&i<units.length-1){n=n/1024;i++}
  return Number(n.toFixed(n>=100?0:1))+' '+units[i]
}
export const platform=p=>({darwin:'macOS',linux:'Linux',windows:'Windows'}[p]||p)
export function when(t,full=false){
  if(!t)return '未连接'
  const date=new Date(t)
  const pad=n=>('0'+n).slice(-2)
  const hm=pad(date.getHours())+':'+pad(date.getMinutes())
  if(!full&&date.toDateString()===new Date().toDateString())return hm
  return (full||date.getFullYear()!==new Date().getFullYear()?date.getFullYear()+'-':'')+pad(date.getMonth()+1)+'-'+pad(date.getDate())+' '+hm
}
export function rate(item,job,now){
 if(!item.rate||item.offset>=job.bytes||now-item.updated>20000)return ''
 const seconds=Math.ceil((job.bytes-item.offset)/item.rate)
 const eta=seconds<60?seconds+' 秒':seconds<3600?Math.ceil(seconds/60)+' 分钟':(seconds/3600).toFixed(1)+' 小时'
 return bytes(item.rate)+'/s · 约 '+eta
}
export function retention(ms){
 if(ms%86400000===0)return ms/86400000+' 天'
 if(ms%3600000===0)return ms/3600000+' 小时'
 return Math.ceil(ms/60000)+' 分钟'
}
export function percent(n,d){return n>=d?100:Math.max(0,Math.floor(100*n/Math.max(1,d)))}
export function phase(j){
  if(['expired','canceled'].includes(j.stage))return 'ended'
  if(j.stage==='completed')return 'done'
  if(j.localError||j.deliveries.some(d=>d.state==='failed'))return 'issue'
  if(j.stage==='uploading'||j.stage==='queued'||j.deliveries.some(d=>d.state==='receiving'))return 'running'
  return 'waiting'
}
export function info(j,device,now){
  const group=phase(j), mult=j.deliveries.length>1
  let label='',pct=null
  const n=j.deliveries.filter(t=>t.state==='saved').length
  if(group==='done')label='已送达'
  else if(group==='ended')label=j.stage==='expired'?'已过期':n?'部分送达':'已取消'
  else if(group==='issue')label=j.localError?'上传中断':'接收失败'
  else if(j.stage==='queued')label='排队中'
  else if(j.stage==='uploading'){
    pct=percent(j.offset,j.bytes)
    label=pct===100?'暂存校验中':'上传中'
  }else if(group==='waiting')label='已暂存'
  else{
    const target=j.deliveries.find(t=>t.state==='receiving')
    pct=percent(target.offset,j.bytes)
    label=device(target.device).paused?'接收暂停':now-device(target.device).lastSeen>25000?'等待重连':pct===100?'保存校验中':'接收中'
  }
  return {label,group,pct,detail:mult?n+'/'+j.deliveries.length+' 已送达':''}
}
export function targetStatus(t,dev,j,now){
  if(t.state==='saved')return '已送达'
  if(t.state==='canceled')return '已取消'
  if(t.state==='expired')return '已过期'
  if(t.state==='failed')return '接收失败'
  if(!j.storedAt)return '等待上传'
  if(dev.paused)return '已暂停接收'
  if(!dev.lastSeen||now-dev.lastSeen>25000)return '等待上线'
  if(t.state==='receiving')return t.offset===j.bytes?'校验并保存':'接收中'
  return '等待接收'
}
export function mergeJobs(snapshot,pending){
  const items=new Map(pending.map(p=>[p.id,p]))
  const jobs=snapshot.jobs.map(j=>{
    const p=items.get(j.id)
    items.delete(j.id)
    return {...j,localError:j.stage==='uploading'?p?.error:null,local:!!p}
  })
  for(const p of items.values()){
    jobs.unshift({...p,stage:'queued',local:true,offset:0,from:snapshot.self,localError:p.error,
      deliveries:p.to.map(device=>({device,state:'waiting',offset:0}))})
  }
  return jobs.sort((a,b)=>b.created-a.created)
}
