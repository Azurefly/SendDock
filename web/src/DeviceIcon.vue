<script setup>
import {Monitor,Laptop,Server} from 'lucide-vue-next'
defineProps({device:Object})
</script>
<template><component :is="device?.platform==='linux'||device?.name?.includes('Linux')?Server:device?.platform==='windows'||device?.name?.includes('PC')?Monitor:Laptop" :size="19" :stroke-width="1.8"/></template>
