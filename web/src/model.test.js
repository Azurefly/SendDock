import {test} from 'node:test'
import assert from 'node:assert/strict'
import {info,percent,rate,phase,targetStatus,mergeJobs,retention} from './model.js'

const now=1000000, lookup=id=>({name:id,lastSeen:now-100})
test('a signed partial delivery stays visible until all devices receive',()=>{
 const job={stage:'stored',storedAt:now-1500,bytes:100,deliveries:[{device:'A',state:'saved',offset:100},{device:'B',state:'waiting',offset:0}]}
 assert.deepEqual(info(job,lookup,now),{label:'已暂存',group:'waiting',pct:null,detail:'1/2 已送达'})
 const d=job.deliveries[1]
 assert.equal(targetStatus(d,{paused:true},job,now),'已暂停接收')
 assert.equal(targetStatus(d,{lastSeen:0},job,now),'等待上线')
 d.state='receiving';d.offset=100
 assert.equal(info(job,lookup,now).label,'保存校验中')
 d.state='failed'
 assert.equal(phase(job),'issue')
 job.stage='canceled'
 assert.equal(info(job,lookup,now).label,'部分送达')
})
test('local pending rows merge without duplicating server progress',()=>{
 const rows=mergeJobs({self:'A',jobs:[{stage:'uploading',id:'j1',created:1,offset:124}]},[{id:'j1',to:['B'],error:'test'},{id:'j2',to:['C'],created:2}])
 assert.equal(rows.length,2)
 assert.equal(rows[0].stage,'queued')
 assert.equal(rows[1].localError,'test')
 assert.equal(rows[1].offset,124)
})
test('speed, percent and retention are bounded and age out',()=>{
 assert.equal(percent(99,100),99)
 assert.equal(percent(101,100),100)
 assert.equal(retention(168*3600000),'7 天')
 assert.equal(rate({rate:100,offset:100,updated:now},{bytes:500},now),'100 B/s · 约 4 秒')
 assert.equal(rate({rate:100,offset:100,updated:now-21000},{bytes:500},now),'')
})
