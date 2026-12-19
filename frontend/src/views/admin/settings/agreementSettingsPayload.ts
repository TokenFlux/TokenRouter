import { useI18n } from 'vue-i18n'
import { useAppStore } from '@/stores/app'
import type { useAgreementSettings } from './useAgreementSettings'
import type { SettingsForm } from './settingsState'
import type { UpdateSettingsRequest } from '@/api/admin/settings.types'

/**
 * agreementSettingsPayload.ts validates normalized login agreements on the
 * shared draft and builds the agreement fields of the bulk settings request.
 * An enabled confirmation requires at least one document, every retained
 * document requires a title, and normalized IDs must remain unique even when
 * confirmation is disabled. The validator reports the first failed condition
 * through the page toast store.
 *
 * Document normalization constructs candidate records first so rejection
 * leaves the editable collection intact for correction. Once every check
 * succeeds, the accepted mode and normalized collection replace their draft
 * values together before later domain checks run, and the serializer forwards
 * those accepted fields and revision date into the outgoing request.
 */

/**
 * createAgreementSettingsValidation connects document normalization to translated error
 * feedback for the shared draft. Supply actions bound to that same form so the returned
 * validation step checks the document collection that its serializer will consume.
 */
export function createAgreementSettingsValidation(
  form: Pick<
    SettingsForm,
    'login_agreement_enabled' | 'login_agreement_mode' | 'login_agreement_documents'
  >,
  actions: Pick<
    ReturnType<typeof useAgreementSettings>,
    'normalizeLoginAgreementDocumentsForSave' | 'findDuplicateLoginAgreementDocumentId'
  >,
) {
  // Validation feedback uses the page locale and toast store, while controller
  // actions operate on the same draft captured by this factory.
  const { t } = useI18n()
  const appStore = useAppStore()
  const { normalizeLoginAgreementDocumentsForSave, findDuplicateLoginAgreementDocumentId } = actions

  /**
   * normalizeDocuments accepts normalized agreement records and publishes them to the
   * draft after all document checks succeed. Enabled confirmation requires at least one
   * retained document; every retained document requires a title and a unique normalized
   * slug. The first failed check emits its specific error and returns false while the
   * editable collection remains available.
   *
   * After acceptance, checkbox remains checkbox and every other mode becomes modal,
   * followed by replacement of the document array. Later bulk-validation failures do not
   * undo these accepted draft changes, so the coordinator can retry using the normalized
   * values.
   */
  function normalizeDocuments(): boolean {
    const normalizedLoginAgreementDocuments = normalizeLoginAgreementDocumentsForSave()

    if (form.login_agreement_enabled && normalizedLoginAgreementDocuments.length === 0) {
      appStore.showError(t('admin.settings.loginAgreement.documentsRequired'))
      return false
    }

    const emptyTitleDocument = normalizedLoginAgreementDocuments.find((doc) => !doc.title)

    if (emptyTitleDocument) {
      appStore.showError(t('admin.settings.loginAgreement.documentTitleRequired'))
      return false
    }

    const duplicateLoginAgreementDocumentId = findDuplicateLoginAgreementDocumentId(
      normalizedLoginAgreementDocuments,
    )

    if (duplicateLoginAgreementDocumentId) {
      appStore.showError(
        t('admin.settings.loginAgreement.documentSlugDuplicate', {
          id: duplicateLoginAgreementDocumentId,
        }),
      )
      return false
    }

    // Agreement mode accepts the checkbox variant and otherwise uses modal
    // confirmation, matching the value applied when initial settings are hydrated.
    form.login_agreement_mode = form.login_agreement_mode === 'checkbox' ? 'checkbox' : 'modal'

    form.login_agreement_documents = normalizedLoginAgreementDocuments
    return true
  }
  return { normalizeDocuments }
}

/**
 * buildAgreementSettingsPayload returns agreement flags, mode, revision date, and the
 * current document array. Call it after agreement validation; the array and its localized
 * envelopes retain their shared draft references until request encoding.
 */
export function buildAgreementSettingsPayload(
  form: Pick<
    SettingsForm,
    | 'login_agreement_enabled'
    | 'login_agreement_mode'
    | 'login_agreement_updated_at'
    | 'login_agreement_documents'
  >,
): Pick<
  UpdateSettingsRequest,
  | 'login_agreement_enabled'
  | 'login_agreement_mode'
  | 'login_agreement_updated_at'
  | 'login_agreement_documents'
> {
  return {
    login_agreement_enabled: form.login_agreement_enabled,

    login_agreement_mode: form.login_agreement_mode,

    login_agreement_updated_at: form.login_agreement_updated_at,

    login_agreement_documents: form.login_agreement_documents,
  }
}
