<script setup>
import {onMounted, ref} from 'vue'
import {X} from 'lucide-vue-next'
defineProps({title:String,locked:Boolean})
defineEmits(['close'])
const dlg=ref(null)
onMounted(()=>dlg.value.showModal())
</script>
<template>
 <dialog ref="dlg" :aria-label="title" @cancel.prevent="!locked&&$emit('close')" @click.self="!locked&&$emit('close')">
  <div class="panel">
   <div class="panel-title"><h2>{{title}}</h2><button v-if="!locked" aria-label="关闭" class="icon-btn" @click="$emit('close')"><X :size="19"/></button></div>
   <slot/>
  </div>
 </dialog>
</template>
