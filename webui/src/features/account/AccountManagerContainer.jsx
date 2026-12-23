import { useState } from 'react'
import { useI18n } from '../../i18n'
import { useAccountsData } from './useAccountsData'
import { useAccountActions } from './useAccountActions'
import QueueCards from './QueueCards'
import ApiKeysPanel from './ApiKeysPanel'
import AccountsTable from './AccountsTable'
import AddKeyModal from './AddKeyModal'
import AddAccountModal from './AddAccountModal'
import EditAccountModal from './EditAccountModal'
import ElasticPoolModal from './ElasticPoolModal'
import GeminiQuotaModal from './GeminiQuotaModal'
import MuseQuotaModal from './MuseQuotaModal'
import GrokQuotaModal from './GrokQuotaModal'
import GeminiPoolQuotaCard from './GeminiPoolQuotaCard'
import CodexLoginModal from './CodexLoginModal'

export default function AccountManagerContainer({ config, onRefresh, onMessage, authFetch }) {
    const { t } = useI18n()
    const apiFetch = authFetch || fetch
    const [quotaAccount, setQuotaAccount] = useState(null)
    const [showCodexLogin, setShowCodexLogin] = useState(false)

    const {
        queueStatus,
        keysExpanded,
        setKeysExpanded,
        accounts,
        page,
        pageSize,
        totalPages,
        totalAccounts,
        loadingAccounts,
        fetchAccounts,
        changePageSize,
        resolveAccountIdentifier,
        searchQuery,
        handleSearchChange,
        filterProvider,
        handleFilterProviderChange,
        filterPoolType,
        handleFilterPoolTypeChange,
        filterStatus,
        handleFilterStatusChange,
        filterProxy,
        handleFilterProxyChange,
        handleResetFilters,
        accountStats,
    } = useAccountsData({ apiFetch })

    const {
        showAddKey,
        openAddKey,
        openEditKey,
        closeKeyModal,
        editingKey,
        showAddAccount,
        openAddAccount,
        closeAddAccount,
        showEditAccount,
        editingAccount,
        editAccount,
        setEditAccount,
        openEditAccount,
        closeEditAccount,
        newKey,
        setNewKey,
        copiedKey,
        setCopiedKey,
        newAccount,
        setNewAccount,
        loading,
        testing,
        testingAll,
        batchProgress,
        sessionCounts,
        deletingSessions,
        updatingProxy,
        togglingEnabled,
        togglingAllEnabled,
        addKey,
        deleteKey,
        addAccount,
        updateAccount,
        deleteAccount,
        testAccount,
        testAllAccounts,
        deleteAllSessions,
        updateAccountProxy,
        toggleAccountEnabled,
        toggleAllAccountsEnabled,
        showElasticPool,
        openElasticPool,
        closeElasticPool,
        elasticPool,
        setElasticPool,
        savingElasticPool,
        saveElasticPool,
    } = useAccountActions({
        apiFetch,
        t,
        onMessage,
        onRefresh,
        config,
        fetchAccounts,
        resolveAccountIdentifier,
    })

    return (
        <div className="space-y-6">
            {Boolean(config?.env_source_present) && (
                <div className={`rounded-xl border px-4 py-3 text-sm ${
                    config?.env_writeback_enabled
                        ? (config?.env_backed ? 'border-amber-500/30 bg-amber-500/10 text-amber-600' : 'border-emerald-500/30 bg-emerald-500/10 text-emerald-600')
                        : 'border-amber-500/30 bg-amber-500/10 text-amber-600'
                }`}>
                    <p className="font-medium">
                        {config?.env_writeback_enabled
                            ? (config?.env_backed
                                ? t('accountManager.envModeWritebackPendingTitle')
                                : t('accountManager.envModeWritebackActiveTitle'))
                            : t('accountManager.envModeRiskTitle')}
                    </p>
                    <p className="mt-1 text-xs opacity-90">
                        {config?.env_writeback_enabled
                            ? t('accountManager.envModeWritebackDesc', { path: config?.config_path || 'config.json' })
                            : t('accountManager.envModeRiskDesc')}
                    </p>
                </div>
            )}

            <QueueCards queueStatus={queueStatus} t={t} />

            <GeminiPoolQuotaCard
                accounts={accounts}
                apiFetch={apiFetch}
                t={t}
                onViewQuota={(acc) => setQuotaAccount(acc)}
            />

            <ApiKeysPanel
                t={t}
                config={config}
                keysExpanded={keysExpanded}
                setKeysExpanded={setKeysExpanded}
                onAddKey={openAddKey}
                onEditKey={openEditKey}
                copiedKey={copiedKey}
                setCopiedKey={setCopiedKey}
                onDeleteKey={deleteKey}
            />

            <AccountsTable
                t={t}
                accounts={accounts}
                loadingAccounts={loadingAccounts}
                testing={testing}
                testingAll={testingAll}
                batchProgress={batchProgress}
                sessionCounts={sessionCounts}
                deletingSessions={deletingSessions}
                updatingProxy={updatingProxy}
                togglingEnabled={togglingEnabled}
                togglingAllEnabled={togglingAllEnabled}
                totalAccounts={totalAccounts}
                page={page}
                pageSize={pageSize}
                totalPages={totalPages}
                resolveAccountIdentifier={resolveAccountIdentifier}
                proxies={config?.proxies || []}
                elasticPoolEnabled={Boolean(config?.elastic_pool?.enabled)}
                onOpenElasticPool={openElasticPool}
                onTestAll={testAllAccounts}
                onShowAddAccount={openAddAccount}
                onShowCodexLogin={() => setShowCodexLogin(true)}
                onEditAccount={openEditAccount}
                onTestAccount={testAccount}
                onViewQuota={acc => setQuotaAccount(acc)}
                onDeleteAccount={deleteAccount}
                onDeleteAllSessions={deleteAllSessions}
                onUpdateAccountProxy={updateAccountProxy}
                onToggleAccountEnabled={toggleAccountEnabled}
                onToggleAllAccountsEnabled={toggleAllAccountsEnabled}
                onPrevPage={() => fetchAccounts(page - 1, pageSize, searchQuery, filterProvider, filterPoolType, filterStatus, filterProxy)}
                onNextPage={() => fetchAccounts(page + 1, pageSize, searchQuery, filterProvider, filterPoolType, filterStatus, filterProxy)}
                onPageSizeChange={changePageSize}
                searchQuery={searchQuery}
                onSearchChange={handleSearchChange}
                filterProvider={filterProvider}
                onFilterProviderChange={handleFilterProviderChange}
                filterPoolType={filterPoolType}
                onFilterPoolTypeChange={handleFilterPoolTypeChange}
                filterStatus={filterStatus}
                onFilterStatusChange={handleFilterStatusChange}
                filterProxy={filterProxy}
                onFilterProxyChange={handleFilterProxyChange}
                onResetFilters={handleResetFilters}
                accountStats={accountStats}
                envBacked={Boolean(config?.env_backed)}
            />

            <AddKeyModal
                show={showAddKey}
                t={t}
                editingKey={editingKey}
                newKey={newKey}
                setNewKey={setNewKey}
                loading={loading}
                onClose={closeKeyModal}
                onAdd={addKey}
                accounts={config?.accounts || []}
            />

            <AddAccountModal
                show={showAddAccount}
                t={t}
                newAccount={newAccount}
                setNewAccount={setNewAccount}
                loading={loading}
                onClose={closeAddAccount}
                onAdd={addAccount}
            />

            <EditAccountModal
                show={showEditAccount}
                t={t}
                editingAccount={editingAccount}
                editAccount={editAccount}
                setEditAccount={setEditAccount}
                loading={loading}
                onClose={closeEditAccount}
                onSave={updateAccount}
            />

            <ElasticPoolModal
                show={showElasticPool}
                t={t}
                elasticPool={elasticPool}
                setElasticPool={setElasticPool}
                loading={savingElasticPool}
                onClose={closeElasticPool}
                onSave={saveElasticPool}
            />

            {Boolean(quotaAccount) && (
                quotaAccount.provider === 'muse' ? (
                    <MuseQuotaModal
                        show
                        account={quotaAccount}
                        apiFetch={apiFetch}
                        t={t}
                        onClose={() => setQuotaAccount(null)}
                    />
                ) : quotaAccount.provider === 'grok' ? (
                    <GrokQuotaModal
                        show
                        account={quotaAccount}
                        apiFetch={apiFetch}
                        t={t}
                        onClose={() => setQuotaAccount(null)}
                        onMessage={onMessage}
                    />
                ) : (
                    <GeminiQuotaModal
                        show
                        account={quotaAccount}
                        apiFetch={apiFetch}
                        t={t}
                        onClose={() => setQuotaAccount(null)}
                    />
                )
            )}

            <CodexLoginModal
                isOpen={showCodexLogin}
                onClose={() => setShowCodexLogin(false)}
                authFetch={apiFetch}
                onSuccess={() => {
                    fetchAccounts()
                    onRefresh?.()
                }}
                onMessage={onMessage}
            />
        </div>
    )
}
