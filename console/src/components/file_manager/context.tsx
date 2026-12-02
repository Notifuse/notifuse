import React, { Suspense, createContext, lazy, useContext, useState } from 'react'
import { Modal, App, Button, Spin } from 'antd'
import type { FileManagerSettings, StorageObject } from './interfaces'
import { useLingui } from '@lingui/react/macro'
import { LazyLoadBoundary } from '../common/LazyLoadBoundary'

interface FileManagerContextValue {
  SelectFileButton: React.FC<SelectFileButtonProps>
}

interface SelectFileButtonProps {
  onSelect: (url: string) => void
  acceptFileType?: string
  acceptItem?: (item: StorageObject) => boolean
  buttonText?: string
  disabled?: boolean
  size?: 'small' | 'middle' | 'large'
  block?: boolean
  type?: 'primary' | 'default' | 'dashed' | 'link' | 'text'
  ghost?: boolean
  style?: React.CSSProperties
  maxFileSizeWarning?: number // Threshold in bytes, default 200KB (204800)
  // Where the file goes, ended in the picker's footer: "· will be inserted into {targetLabel}".
  targetLabel?: string
}

interface FileManagerProviderProps {
  children: React.ReactNode
  workspaceId: string
  settings?: FileManagerSettings
  onUpdateSettings: (settings: FileManagerSettings) => Promise<void>
  settingsInfo?: React.ReactNode
  readOnly?: boolean
  canEditSettings?: boolean
}

// The provider sits on every workspace page; the file manager itself (explorer, uploads, storage
// settings) loads only when a picker opens.
const FileManager = lazy(() => import('./fileManager').then((module) => ({ default: module.FileManager })))

const FileManagerContext = createContext<FileManagerContextValue | undefined>(undefined)

export const FileManagerProvider: React.FC<FileManagerProviderProps> = ({
  children,
  workspaceId,
  settings,
  onUpdateSettings,
  settingsInfo,
  readOnly = false,
  canEditSettings = false
}) => {
  const { t } = useLingui()
  const { message } = App.useApp()

  const [isModalVisible, setIsModalVisible] = useState(false)
  const [currentOptions, setCurrentOptions] = useState<{
    onSelect: (url: string) => void
    acceptFileType?: string
    acceptItem?: (item: StorageObject) => boolean
    maxFileSizeWarning?: number
    targetLabel?: string
  } | null>(null)
  // The picker reopens at the last folder visited, for the rest of the session.
  const [pickerPath, setPickerPath] = useState('')
  const [warningModalVisible, setWarningModalVisible] = useState(false)
  const [pendingFile, setPendingFile] = useState<StorageObject | null>(null)

  // Close file manager modal
  const closeModal = () => {
    setIsModalVisible(false)
    setCurrentOptions(null)
  }

  // Handle file selection from file manager
  const handleFileSelect = (items: StorageObject[]) => {
    if (currentOptions?.onSelect && items.length > 0) {
      const selectedFile = items[0]
      if (selectedFile.file_info?.url) {
        const maxSize = currentOptions.maxFileSizeWarning ?? 204800 // Default 200KB

        // Check if file exceeds size threshold
        if (selectedFile.file_info.size > maxSize) {
          setPendingFile(selectedFile)
          setWarningModalVisible(true)
          return
        }

        // File is under threshold, proceed normally
        currentOptions.onSelect(selectedFile.file_info.url)
        message.success(t`Selected: ${selectedFile.name}`)
        closeModal()
      }
    }
  }

  // Handle confirm large file selection
  const handleConfirmLargeFile = () => {
    if (pendingFile && currentOptions?.onSelect) {
      currentOptions.onSelect(pendingFile.file_info.url)
      message.success(t`Selected: ${pendingFile.name}`)
    }
    setWarningModalVisible(false)
    setPendingFile(null)
    closeModal()
  }

  // Handle cancel large file selection
  const handleCancelLargeFile = () => {
    setWarningModalVisible(false)
    setPendingFile(null)
  }

  // Handle file manager errors
  const handleFileManagerError = (error: Error) => {
    console.error('File manager error:', error)
    message.error(t`File manager error: ` + error.toString())
  }

  // SelectFileButton component
  const SelectFileButton: React.FC<SelectFileButtonProps> = ({
    onSelect,
    acceptFileType = 'image/*',
    acceptItem = (item) => !item.is_folder && item.file_info?.content_type?.startsWith('image/'),
    buttonText = 'Browse Files',
    disabled = false,
    size = 'small',
    block = false,
    type = 'primary',
    ghost = false,
    style,
    maxFileSizeWarning,
    targetLabel
  }) => {
    const handleOpenFileManager = () => {
      setCurrentOptions({
        onSelect,
        acceptFileType,
        acceptItem,
        maxFileSizeWarning,
        targetLabel
      })
      setIsModalVisible(true)
    }

    return (
      <Button
        block={block}
        size={size}
        type={type}
        ghost={ghost}
        disabled={disabled}
        onClick={handleOpenFileManager}
        style={style}
      >
        {buttonText}
      </Button>
    )
  }

  const contextValue: FileManagerContextValue = {
    SelectFileButton
  }

  return (
    <FileManagerContext.Provider value={contextValue}>
      {children}

      {/* File Manager Modal */}
      <Modal
        title={
          (currentOptions?.acceptFileType || 'image/*').startsWith('image/') ? t`Choose an image` : t`Choose a file`
        }
        open={isModalVisible}
        onCancel={closeModal}
        footer={null}
        width="min(1200px, calc(100vw - 64px))"
        style={{ top: 20 }}
        styles={{ body: { padding: 0 } }}
        zIndex={1300}
        destroyOnHidden
      >
        {currentOptions && (
          <LazyLoadBoundary>
            <Suspense
              fallback={
                <div className="flex justify-center py-16">
                  <Spin />
                </div>
              }
            >
              <FileManager
                key={`filemanager-${readOnly}-${!!currentOptions}`}
                mode="picker"
                workspaceId={workspaceId}
                settings={settings}
                onUpdateSettings={onUpdateSettings}
                onSelect={handleFileSelect}
                onError={handleFileManagerError}
                acceptFileType={currentOptions.acceptFileType || 'image/*'}
                acceptItem={
                  currentOptions.acceptItem ||
                  ((item) => !item.is_folder && item.file_info?.content_type?.startsWith('image/'))
                }
                height={600}
                withSelection={true}
                multiple={false}
                settingsInfo={settingsInfo}
                readOnly={readOnly}
                canEditSettings={canEditSettings}
                controlledPath={pickerPath}
                onPathChange={setPickerPath}
                targetLabel={currentOptions.targetLabel}
                onCancel={closeModal}
              />
            </Suspense>
          </LazyLoadBoundary>
        )}
      </Modal>

      {/* Large File Warning Modal */}
      <Modal
        title={t`Large File Warning`}
        open={warningModalVisible}
        onCancel={handleCancelLargeFile}
        footer={[
          <Button key="cancel" onClick={handleCancelLargeFile}>
            {t`Cancel`}
          </Button>,
          <Button key="confirm" type="primary" onClick={handleConfirmLargeFile}>
            {t`Use Anyway`}
          </Button>
        ]}
        zIndex={1400}
      >
        <p>
          {t`The selected file`} <strong>{pendingFile?.name}</strong> {t`is`}{' '}
          <strong>{pendingFile?.file_info?.size_human}</strong>.
        </p>
        <p>
          {t`Large images can significantly slow down email loading times for recipients, especially on mobile devices or slow connections.`}
        </p>
        <p>{t`Are you sure you want to use this file?`}</p>
      </Modal>
    </FileManagerContext.Provider>
  )
}

// eslint-disable-next-line react-refresh/only-export-components -- Hook co-located with provider
export const useFileManager = (): FileManagerContextValue => {
  const context = useContext(FileManagerContext)
  if (context === undefined) {
    throw new Error('useFileManager must be used within a FileManagerProvider')
  }
  return context
}

export default FileManagerProvider
