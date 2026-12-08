<script setup lang="ts">
import {computed, ref} from 'vue';
import {POST} from '../modules/fetch.ts';
import {showErrorToast} from '../modules/toast.ts';
import {trString} from '../modules/i18n.ts';

export type AnorakApproval = {
  status: 'waiting' | 'approved' | 'rejected' | 'timed_out' | 'cancelled' | 'unapprovable',
  message: string,
  approvers: string[],
  deadline: number,
  canDecide: boolean,
  why?: string,
  decidedBy?: string,
  decidedAt?: number,
  comment?: string,
  reason?: string,
  link: string,
  draftNote?: string, // a draft run's card says so
};

export type AnorakApprovalLocale = {
  title: string,
  who: string,
  giveUp: string,
  comment: string,
  approve: string,
  reject: string,
  approved: string,
  rejected: string,
  timedOut: string,
  cancelled: string,
  unapprovable: string,
};

const props = defineProps<{
  approval: AnorakApproval,
  locale: AnorakApprovalLocale,
}>();
const emit = defineEmits<{decided: []}>();

const comment = ref('');
const sending = ref(false);

const outcome = computed(() => {
  const a = props.approval;
  switch (a.status) {
    case 'approved': return trString(props.locale.approved, a.decidedBy!);
    case 'rejected': return trString(props.locale.rejected, a.decidedBy!);
    case 'timed_out': return props.locale.timedOut;
    case 'cancelled': return props.locale.cancelled;
    case 'unapprovable': return props.locale.unapprovable;
    default: return '';
  }
});

async function decide(decision: 'approve' | 'reject') {
  sending.value = true;
  try {
    const data = new FormData();
    data.append('decision', decision);
    data.append('comment', comment.value);
    const resp = await POST(props.approval.link, {data});
    if (!resp.ok) {
      const body = await resp.json().catch(() => ({}));
      showErrorToast(body.errorMessage || resp.statusText);
      return;
    }
    comment.value = '';
    emit('decided');
  } finally {
    sending.value = false;
  }
}
</script>
<template>
  <div class="anorak-approval-card" :class="`approval-${approval.status}`">
    <div class="anorak-approval-head">
      <strong>{{ locale.title }}</strong>
      <span v-if="approval.status === 'waiting'" class="tw-text-text-light-2">
        {{ locale.giveUp }} <relative-time :datetime="String(approval.deadline)"/>
      </span>
      <span v-else class="anorak-approval-outcome">{{ outcome }}</span>
    </div>
    <div v-if="approval.draftNote" class="anorak-approval-why">{{ approval.draftNote }}</div>
    <div v-if="approval.message" class="anorak-approval-message">{{ approval.message }}</div>
    <div v-if="approval.status === 'unapprovable'" class="anorak-approval-why">{{ approval.reason }}</div>
    <blockquote v-if="approval.comment" class="anorak-approval-comment">{{ approval.comment }}</blockquote>
    <div v-if="approval.status === 'waiting'" class="anorak-approval-who">
      {{ locale.who }}: <span v-for="name in approval.approvers" :key="name" class="ui small basic label">{{ name }}</span>
    </div>
    <form v-if="approval.status === 'waiting' && approval.canDecide" class="anorak-approval-form" @submit.prevent>
      <textarea v-model="comment" rows="2" maxlength="1000" :placeholder="locale.comment" :aria-label="locale.comment"/>
      <div class="flex-text-block">
        <button type="button" class="ui small primary button" :disabled="sending" @click="decide('approve')">{{ locale.approve }}</button>
        <button type="button" class="ui small red basic button" :disabled="sending" @click="decide('reject')">{{ locale.reject }}</button>
      </div>
    </form>
    <div v-else-if="approval.status === 'waiting' && approval.why" class="anorak-approval-why">{{ approval.why }}</div>
  </div>
</template>
<style scoped>
.anorak-approval-card {
  margin: 12px;
  padding: 12px 14px;
  border: 1px solid var(--color-secondary);
  border-left: 3px solid var(--color-yellow);
  border-radius: var(--border-radius);
  background: var(--color-box-body);
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.anorak-approval-card.approval-approved { border-left-color: var(--color-green); }
.anorak-approval-card.approval-rejected,
.anorak-approval-card.approval-timed_out,
.anorak-approval-card.approval-unapprovable { border-left-color: var(--color-red); }
.anorak-approval-card.approval-cancelled { border-left-color: var(--color-secondary-dark-2); }
.anorak-approval-head {
  display: flex;
  gap: 8px;
  align-items: baseline;
  flex-wrap: wrap;
}
.anorak-approval-message {
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
.anorak-approval-comment {
  margin: 0;
  padding-left: 8px;
  border-left: 2px solid var(--color-secondary);
  white-space: pre-wrap;
  overflow-wrap: anywhere;
}
.anorak-approval-why {
  color: var(--color-text-light-2);
}
.anorak-approval-form {
  display: flex;
  flex-direction: column;
  gap: 8px;
}
.anorak-approval-form textarea {
  width: 100%;
  resize: vertical;
}
</style>
