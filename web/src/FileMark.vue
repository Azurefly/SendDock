<script setup>
import {computed} from 'vue'
import {FileBox, FileText,FileCode2,FileImage,FolderClosed,FileSpreadsheet,FileVideo,FileAudio,File} from 'lucide-vue-next'
const props=defineProps({name:String,folder:Boolean})
const icon=computed(()=>{
 if(props.folder)return [FolderClosed,'gold']
 const ext=props.name?.split('.').pop().toLowerCase()
 if(['zip','tar','gz','rar','xz','7z','dmg','jar','tgz','bz2'].includes(ext))return [FileBox,'gold']
 if(['txt','doc','docx','rtf','md'].includes(ext))return [FileText,'blue']
 if(['pdf','ppt','pptx'].includes(ext))return [FileText,'red']
 if(['py','js','go','java','ts','rs','json','html','sh','css'].includes(ext))return [FileCode2,'indigo']
 if(['xls','csv','xlsx'].includes(ext))return [FileSpreadsheet,'green']
 if(['jpg','webp','png','heic','gif','svg','jpeg','psd','avif'].includes(ext))return [FileImage,'teal']
 if(['mp4','mkv','mov','wav','avi','webm'].includes(ext))return [FileVideo,'indigo']
 if(['flac','m4a','mp3','aac'].includes(ext))return [FileAudio,'red']
 return [File,'blue']
})
</script>
<template><span :class="['file-icon',icon[1]]"><component :is="icon[0]" :size="21" :stroke-width="1.8"/></span></template>
