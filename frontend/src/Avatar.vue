<script setup>
import { colorFor } from './identity'
defineProps({ person: { type: Object, required: true } })
</script>

<template>
  <div class="avatar" :data-color="colorFor(person.id)">{{ Array.from(person.nickname)[0] }}</div>
</template>
